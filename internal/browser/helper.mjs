// DART's browser helper. DART writes this file to a private directory
// and runs it with Node; it drives Playwright for DART's browser steps.
//
// Protocol, version 1: one JSON object per line. DART writes requests on
// stdin, {"id": 1, "op": "goto", "params": {...}}, and the helper answers
// each on stdout, in any order, with {"id": 1, "result": {...}} or
// {"id": 1, "error": {"code": "...", "message": "..."}}. The first
// request is hello; an op the helper does not know is answered with the
// code "unsupported", so DART can tell what an older helper lacks.
// stderr is a log, which DART redacts before it records it. The helper
// never logs a request's parameters, which can hold secrets.
//
// Where DART passes a pipe for them, named by DART_HELPER_ANSWERS_FD
// (fd 3), the answers go there instead of stdout, so that nothing a
// playwright: script, or a library it uses, writes on stdout can be taken
// for one. Either way, what is written on stdout through process.stdout
// is kept off the protocol: a running script's goes to its log, and the
// rest to the helper's.
//
// Files the helper makes, screenshots, DOM snapshots and traces, it
// writes beside itself, in DART's private directory, and answers with
// their paths; DART moves them into the run record.

import { createRequire } from 'node:module';
import * as nodeModule from 'node:module';
import fs from 'node:fs';
import path from 'node:path';
import readline from 'node:readline';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { format } from 'node:util';

const PROTOCOL = 1;

// OUT is the helper's own directory, where it writes the files it makes.
const OUT = path.dirname(fileURLToPath(import.meta.url));
// MAX_EVENTS bounds the console messages, and the requests, a session
// keeps between two pulls of its events; the rest are counted.
const MAX_EVENTS = 5000;

const sessions = new Map(); // name -> { context, page, browser, ownsBrowser, engine, tracing, events }
const launched = new Map(); // engine and headless -> Promise<Browser>
let pw = null;

class OpError extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}

// answer writes the protocol's lines: on the answers pipe DART passed, or
// on stdout through its own write, which scripts cannot reach.
const answer = (() => {
  const fd = Number(process.env.DART_HELPER_ANSWERS_FD);
  if (Number.isInteger(fd) && fd > 2) {
    const out = fs.createWriteStream('', { fd });
    return (line) => out.write(line);
  }
  const write = process.stdout.write.bind(process.stdout);
  return (line) => write(line);
})();

function send(msg) {
  answer(JSON.stringify(msg) + '\n');
}

// running is the log of the playwright: script that is running, which
// what is written on stdout joins; null when none is. Its lines go to the
// helper's log as they come too, so that a script that never ends leaves
// them.
let running = null;
function scriptLog(lines, text) {
  for (const line of text.split('\n')) {
    lines.push(line);
    log(`script: ${line}`);
  }
}
process.stdout.write = (chunk, encoding, cb) => {
  const text = typeof chunk === 'string' ? chunk : Buffer.from(chunk).toString(typeof encoding === 'string' ? encoding : 'utf8');
  if (running) {
    scriptLog(running, text.replace(/\n$/, ''));
  } else {
    log(`stdout: ${text.replace(/\n$/, '')}`);
  }
  const done = typeof encoding === 'function' ? encoding : cb;
  if (typeof done === 'function') process.nextTick(done);
  return true;
};

function log(line) {
  process.stderr.write(`${new Date().toISOString()} ${line}\n`);
}

// Playwright's messages color their text for a terminal
function plain(s) {
  return String(s).replace(/\u001b\[[0-9;]*m/g, '');
}

// packageRoot walks up from a resolved module file to its package.json.
function packageRoot(file, name) {
  let dir = path.dirname(file);
  for (;;) {
    const pj = path.join(dir, 'package.json');
    if (fs.existsSync(pj)) {
      try {
        const data = JSON.parse(fs.readFileSync(pj, 'utf8'));
        if (data.name === name) return { dir, version: data.version };
      } catch {
        // not this one
      }
    }
    const up = path.dirname(dir);
    if (up === dir) return null;
    dir = up;
  }
}

// findPlaywright tries each place DART names, in order. An exact place is
// a directory whose own node_modules holds Playwright; any other is a
// directory Node's resolution starts from, walking up as require does.
function findPlaywright(search) {
  const tried = [];
  for (const place of search) {
    for (const name of ['playwright', 'playwright-core']) {
      const base = place.exact ? path.join(place.dir, 'node_modules', name) : name;
      if (place.exact && !fs.existsSync(base)) continue;
      try {
        const req = createRequire(path.join(place.dir, 'dart-resolve.js'));
        const file = req.resolve(base);
        const root = packageRoot(file, name);
        if (!root) continue;
        return { module: req(base), name, dir: root.dir, version: root.version, from: place.dir };
      } catch {
        // not here
      }
    }
    tried.push(place.dir);
  }
  return { tried };
}

const OPS = {
  async hello(p) {
    if (p.protocol !== PROTOCOL) {
      throw new OpError('protocol', `this helper speaks protocol ${PROTOCOL}, not ${p.protocol}`);
    }
    const found = findPlaywright(p.search || []);
    const out = { protocol: PROTOCOL, node: process.versions.node, capabilities: Object.keys(OPS) };
    if (!found.module) {
      out.playwright_error = `Playwright was not found (looked from ${found.tried.join(', ') || 'nowhere'})`;
      return out;
    }
    pw = found.module;
    resolveFrom(found.from);
    out.playwright = found.version;
    out.playwright_package = found.name;
    out.playwright_dir = found.dir;
    out.playwright_from = found.from;
    return out;
  },

  async open(p) {
    if (!pw) throw new OpError('no_playwright', 'Playwright is not loaded');
    if (sessions.has(p.session)) throw new OpError('session', `session ${p.session} is already open`);
    const engine = p.engine || 'chromium';
    const type = pw[engine];
    if (!type) throw new OpError('engine', `unknown browser engine ${engine}`);
    const timeout = p.timeout_ms;
    let browser;
    let ownsBrowser = false;
    if (p.connect) {
      try {
        browser = await type.connect(p.connect, { timeout });
      } catch (e) {
        throw versionMismatch(e, p.connect) || e;
      }
      ownsBrowser = true;
    } else {
      const key = `${engine}/${p.headless !== false}`;
      if (!launched.has(key)) {
        const starting = type.launch({ headless: p.headless !== false, timeout });
        launched.set(key, starting);
        starting.catch(() => launched.delete(key));
      }
      browser = await launched.get(key);
    }
    const options = {};
    if (p.base_url) options.baseURL = p.base_url;
    if (p.viewport) options.viewport = p.viewport;
    if (p.locale) options.locale = p.locale;
    if (p.timezone) options.timezoneId = p.timezone;
    if (p.device_scale_factor) options.deviceScaleFactor = p.device_scale_factor;
    if (p.color_scheme) options.colorScheme = p.color_scheme;
    if (p.reduced_motion) options.reducedMotion = p.reduced_motion;
    let context;
    try {
      context = await browser.newContext(options);
      if (p.trace) await context.tracing.start({ screenshots: true, snapshots: true });
    } catch (e) {
      if (context) await context.close().catch(() => {});
      if (ownsBrowser) await browser.close().catch(() => {});
      throw e;
    }
    const page = await context.newPage();
    const s = { context, page, browser, ownsBrowser, engine, tracing: !!p.trace, events: newEvents() };
    watch(s);
    sessions.set(p.session, s);
    log(`opened session ${p.session} (${engine} ${browser.version()})`);
    return { engine, browser_version: browser.version() };
  },

  // close ends a session. A session that traces stops tracing first,
  // and keeps the trace when DART asks, in trace-<n>.zip.
  async close(p) {
    const s = sessions.get(p.session);
    if (!s) return {};
    sessions.delete(p.session);
    const out = {};
    if (s.tracing) {
      try {
        if (p.keep_trace) {
          out.trace = outFile('trace', 'zip');
          await s.context.tracing.stop({ path: out.trace });
        } else {
          await s.context.tracing.stop();
        }
      } catch (e) {
        delete out.trace;
        out.trace_error = plain(e.message).split('\n')[0];
      }
    }
    await s.context.close();
    if (s.ownsBrowser) await s.browser.close();
    log(`closed session ${p.session}`);
    return out;
  },

  // screenshot takes a PNG of the page, the whole of it with full_page,
  // or of the target, with each of mask's targets covered, into
  // screenshot-<n>.png.
  async screenshot(p) {
    const s = session(p);
    const file = outFile('screenshot', 'png');
    const options = { path: file, timeout: p.timeout_ms, animations: 'disabled', caret: 'hide' };
    options.mask = (p.mask || []).map((t) => locate(s.page, t));
    if (p.target) {
      await locate(s.page, p.target).screenshot(options);
    } else {
      await s.page.screenshot({ ...options, fullPage: !!p.full_page });
    }
    return { path: file, url: s.page.url(), title: await title(s.page) };
  },

  // content saves the page's HTML, as the browser has it now, into
  // content-<n>.html.
  async content(p) {
    const s = session(p);
    const file = outFile('content', 'html');
    fs.writeFileSync(file, await s.page.content(), { mode: 0o600 });
    return { path: file, url: s.page.url(), title: await title(s.page) };
  },

  // events returns the console messages and requests a session has seen
  // since it was last asked, and forgets them.
  async events(p) {
    const s = session(p);
    const out = s.events;
    s.events = newEvents();
    return out;
  },

  async goto(p) {
    const s = session(p);
    await s.page.goto(p.url, { timeout: p.timeout_ms });
    return state(s, p);
  },

  async click(p) {
    const s = session(p);
    await locate(s.page, p.target).click({ timeout: p.timeout_ms });
    return state(s, p);
  },

  // fill fills the target. For a secret, DART asks what the field is, so
  // it can warn when the field shows what was typed.
  async fill(p) {
    const s = session(p);
    const loc = locate(s.page, p.target);
    await loc.fill(p.value, { timeout: p.timeout_ms });
    const out = {};
    if (p.secret) {
      out.input_type = await loc
        .evaluate((e) => (e instanceof HTMLInputElement ? e.type : e.tagName.toLowerCase()), null, { timeout: p.timeout_ms })
        .catch(() => '');
    }
    return { ...(await state(s, p)), ...out };
  },

  async select(p) {
    const s = session(p);
    await locate(s.page, p.target).selectOption(p.values, { timeout: p.timeout_ms });
    return state(s, p);
  },

  async press(p) {
    const s = session(p);
    if (p.target) {
      await locate(s.page, p.target).press(p.key, { timeout: p.timeout_ms });
    } else {
      await s.page.keyboard.press(p.key);
    }
    return state(s, p);
  },

  async check(p) {
    const s = session(p);
    await locate(s.page, p.target).check({ timeout: p.timeout_ms });
    return state(s, p);
  },

  async uncheck(p) {
    const s = session(p);
    await locate(s.page, p.target).uncheck({ timeout: p.timeout_ms });
    return state(s, p);
  },

  async read(p) {
    const s = session(p);
    const loc = locate(s.page, p.target);
    const timeout = p.timeout_ms;
    let value;
    if (p.attribute !== undefined) {
      value = await loc.getAttribute(p.attribute, { timeout });
    } else if (p.property === 'value') {
      value = await loc.inputValue({ timeout });
    } else {
      value = await loc.innerText({ timeout });
    }
    return { ...(await state(s, p)), value };
  },

  // query looks once, without waiting: at the page, or at a target's
  // matches. DART polls it for its live assertions.
  async query(p) {
    const s = session(p);
    const out = { url: s.page.url(), title: await title(s.page) };
    if (!p.target) return out;
    const loc = locate(s.page, p.target);
    out.count = await loc.count();
    if (out.count !== 1) return out;
    out.visible = await loc.isVisible();
    const want = p.want || [];
    try {
      if (want.includes('text')) out.text = await loc.innerText({ timeout: 1000 });
      if (want.includes('value')) out.value = await loc.inputValue({ timeout: 1000 });
    } catch (e) {
      out.read_error = plain(e.message).split('\n')[0];
    }
    return out;
  },

  // script runs a playwright: script's function in a session: the
  // module, imported anew each time, so that an edit applies on the next
  // run, and its export, called with the session's live page and context.
  // Its log, and what it writes on stdout, come back with its object, or
  // with what it threw.
  async script(p) {
    const s = session(p);
    const lines = [];
    const result = async (out) => ({ ...out, log: lines, url: s.page.url(), title: await title(s.page) });
    let mod;
    try {
      mod = await importFresh(p.module);
    } catch (e) {
      return result({ error: { message: `importing ${p.name}: ${plain(e && e.message ? e.message : e)}`, stack: stackOf(e) } });
    }
    const name = p.export || 'default';
    const fn = exported(mod, name);
    if (typeof fn !== 'function') {
      const names = Object.keys(mod).filter((k) => typeof mod[k] === 'function');
      const what = p.export ? `no exported function ${p.export}` : 'no default export that is a function';
      return result({
        error: { message: `${p.name} has ${what}${names.length ? ` (its exported functions: ${names.join(', ')})` : ''}`, export: true },
      });
    }
    const logFn = (...args) => scriptLog(lines, format(...args));
    running = lines;
    let value;
    try {
      value = await fn({ page: s.page, context: s.context, inputs: p.inputs || {}, artifactDir: p.artifact_dir, log: logFn });
    } catch (e) {
      return result({ error: { message: plain(e && e.message !== undefined ? e.message : e), stack: stackOf(e) } });
    } finally {
      running = null;
    }
    if (value === undefined) {
      return result({ error: { message: 'it returned nothing, where it must return one JSON object', output: true } });
    }
    let doc;
    try {
      doc = JSON.parse(JSON.stringify(value));
    } catch (e) {
      return result({ error: { message: `what it returned is not JSON (${plain(e.message)}), where it must be one JSON object`, output: true } });
    }
    if (doc === null || typeof doc !== 'object' || Array.isArray(doc)) {
      return result({ error: { message: 'what it returned is JSON but not an object, where it must be one JSON object', output: true } });
    }
    return result({ document: doc });
  },

  // browsers says, for each engine, where Playwright looks for its
  // browser and whether it is there: for dart browser check.
  async browsers() {
    if (!pw) throw new OpError('no_playwright', 'Playwright is not loaded');
    const out = { browsers_path: process.env.PLAYWRIGHT_BROWSERS_PATH || '', engines: {} };
    for (const engine of ['chromium', 'firefox', 'webkit']) {
      const type = pw[engine];
      if (!type) continue;
      let executable = '';
      try {
        executable = type.executablePath();
      } catch {
        // this Playwright has no build of it here
      }
      out.engines[engine] = { executable, installed: executable !== '' && fs.existsSync(executable) };
    }
    return out;
  },

  async shutdown() {
    await cleanup();
    setImmediate(() => process.exit(0));
    return {};
  },
};

// PLAYWRIGHT_SPECIFIERS are the packages a playwright: script imports
// that resolve, when nothing nearer the script provides them, from where
// the helper found Playwright.
const PLAYWRIGHT_SPECIFIERS = ['playwright', 'playwright-core', '@playwright/test'];

const resolveHooks = `
let fallback;
const names = ${JSON.stringify(PLAYWRIGHT_SPECIFIERS)};
export function initialize(data) { fallback = data.parentURL; }
export async function resolve(specifier, context, next) {
  try {
    return await next(specifier, context);
  } catch (e) {
    if (fallback && names.some((n) => specifier === n || specifier.startsWith(n + '/'))) {
      return next(specifier, { ...context, parentURL: fallback });
    }
    throw e;
  }
}`;

// resolveFrom lets scripts' ES module imports of Playwright fall back to
// dir, where the helper found it. Node 20.6 and later offer the hooks.
function resolveFrom(dir) {
  if (typeof nodeModule.register !== 'function') return;
  try {
    nodeModule.register(`data:text/javascript,${encodeURIComponent(resolveHooks)}`, {
      data: { parentURL: pathToFileURL(path.join(dir, 'node_modules', 'dart-resolve.js')).href },
    });
  } catch (e) {
    log(`scripts' imports of Playwright resolve from the scripts alone: ${plain(e.message)}`);
  }
}

// versionMismatch turns Playwright's refusal to connect to a browser
// server of another version into an error that names both, or returns
// null for any other error.
function versionMismatch(e, endpoint) {
  const msg = plain(e && e.message ? e.message : e);
  if (!/version mismatch/i.test(msg)) return null;
  const server = /server version:\s*v?([0-9][0-9.]*)/i.exec(msg);
  const client = /client version:\s*v?([0-9][0-9.]*)/i.exec(msg);
  const sv = server ? server[1] : 'another version';
  const cv = client ? client[1] : 'this version';
  return new OpError(
    'version',
    `the browser server at ${endpoint} runs Playwright ${sv}, but DART's browser helper uses Playwright ${cv}: ` +
      'they must be the same version; run the server with the Playwright DART uses, or point DART at the server\'s (dart browser check says which DART uses)',
  );
}

let loads = 0;
// importFresh imports a module anew: an ES module under a URL it has not
// had, and a CommonJS one out of require's cache.
async function importFresh(file) {
  loads += 1;
  try {
    const req = createRequire(file);
    for (const key of Object.keys(req.cache)) {
      if (!key.includes(`${path.sep}node_modules${path.sep}`)) delete req.cache[key];
    }
  } catch {
    // no CommonJS cache to clear
  }
  const url = pathToFileURL(file);
  url.search = `dart-load=${loads}`;
  return import(url.href);
}

// exported finds an export of a module: a CommonJS module's are on its
// default export too.
function exported(mod, name) {
  if (typeof mod[name] === 'function') return mod[name];
  const d = mod.default;
  if (name !== 'default' && d && typeof d[name] === 'function') return d[name];
  return mod[name];
}

function stackOf(e) {
  return e && typeof e.stack === 'string' ? plain(e.stack) : undefined;
}

let files = 0;
function outFile(kind, ext) {
  files += 1;
  return path.join(OUT, `${kind}-${files}.${ext}`);
}

function newEvents() {
  return { console: [], network: [], dropped_console: 0, dropped_network: 0 };
}

function keep(s, list, entry) {
  if (s.events[list].length >= MAX_EVENTS) {
    s.events[`dropped_${list}`] += 1;
    return;
  }
  s.events[list].push(entry);
}

// watch records a session's console messages and page errors, and its
// requests: the method, URL, status and duration of each, never a header
// or a body.
function watch(s) {
  const started = new WeakMap();
  s.page.on('console', (m) => {
    const where = m.location() || {};
    keep(s, 'console', { time: new Date().toISOString(), level: m.type(), text: m.text(), url: where.url || undefined });
  });
  s.page.on('pageerror', (e) => {
    keep(s, 'console', { time: new Date().toISOString(), level: 'error', source: 'pageerror', text: plain(e && e.message ? e.message : e) });
  });
  s.context.on('request', (r) => started.set(r, Date.now()));
  const done = (r, status, failure) => {
    const begun = started.get(r);
    const entry = { time: new Date().toISOString(), method: r.method(), url: r.url(), resource_type: r.resourceType() };
    if (status !== undefined) entry.status = status;
    if (failure) entry.failure = failure;
    if (begun !== undefined) entry.duration_ms = Date.now() - begun;
    keep(s, 'network', entry);
  };
  s.context.on('requestfinished', (r) => {
    r.response().then(
      (res) => done(r, res ? res.status() : undefined),
      () => done(r),
    );
  });
  s.context.on('requestfailed', (r) => done(r, undefined, (r.failure() || {}).errorText || 'failed'));
}

function session(p) {
  const s = sessions.get(p.session);
  if (!s) throw new OpError('session', `session ${p.session} is not open`);
  return s;
}

function locate(page, t) {
  if (!t) throw new OpError('target', 'no target');
  const exact = t.exact === undefined ? {} : { exact: t.exact };
  if (t.role !== undefined) {
    return page.getByRole(t.role, t.name === undefined ? {} : { name: t.name, ...exact });
  }
  if (t.label !== undefined) return page.getByLabel(t.label, exact);
  if (t.text !== undefined) return page.getByText(t.text, exact);
  if (t.placeholder !== undefined) return page.getByPlaceholder(t.placeholder, exact);
  if (t.testid !== undefined) return page.getByTestId(t.testid);
  if (t.css !== undefined) return page.locator(t.css);
  throw new OpError('target', 'the target names no locator');
}

// title reads the page's title; a page that is navigating has none yet.
async function title(page) {
  try {
    return await page.title();
  } catch {
    return '';
  }
}

// state is the page after an action: once it has loaded what the action
// started, as far as the step's timeout allows.
async function state(s, p) {
  try {
    await s.page.waitForLoadState('load', { timeout: p.timeout_ms });
  } catch {
    // the action is done; the page may load on
  }
  return { url: s.page.url(), title: await title(s.page) };
}

let cleaning = null;
function cleanup() {
  if (!cleaning) {
    cleaning = (async () => {
      for (const [name, s] of sessions) {
        sessions.delete(name);
        await s.context.close().catch(() => {});
        if (s.ownsBrowser) await s.browser.close().catch(() => {});
      }
      for (const starting of launched.values()) {
        const b = await starting.catch(() => null);
        if (b) await b.close().catch(() => {});
      }
      launched.clear();
    })();
  }
  return cleaning;
}

async function handle(msg) {
  const { id, op } = msg;
  const fn = Object.hasOwn(OPS, op) ? OPS[op] : null;
  if (!fn) {
    send({ id, error: { code: 'unsupported', message: `this helper does not support ${op}` } });
    return;
  }
  const start = Date.now();
  try {
    const result = await fn(msg.params || {});
    log(`${op} ok ${Date.now() - start}ms`);
    send({ id, result });
  } catch (e) {
    const code = e.code && typeof e.code === 'string' ? e.code : e.name === 'TimeoutError' ? 'timeout' : 'failed';
    log(`${op} ${code} ${Date.now() - start}ms`);
    send({ id, error: { code, message: plain(e.message) } });
  }
}

function stop(signal) {
  log(`${signal}: closing the browsers`);
  const done = () => process.exit(0);
  setTimeout(done, 3000).unref();
  cleanup().then(done, done);
}
process.on('SIGTERM', () => stop('SIGTERM'));
process.on('SIGINT', () => stop('SIGINT'));
process.on('unhandledRejection', (e) => log(`unhandled: ${plain(e && e.message ? e.message : e).split('\n')[0]}`));

const lines = readline.createInterface({ input: process.stdin });
lines.on('line', (line) => {
  if (!line.trim()) return;
  let msg;
  try {
    msg = JSON.parse(line);
  } catch {
    log('a request that is not JSON');
    send({ id: null, error: { code: 'protocol', message: 'a request that is not JSON' } });
    return;
  }
  handle(msg);
});
// DART has gone: close what is open, and end
lines.on('close', () => stop('stdin closed'));
log(`helper started, protocol ${PROTOCOL}, node ${process.versions.node}`);
