# Procedures, `dart validate`, `dart run` and `dart test`

Procedures are DART's versioned definition format. A procedure describes an
operation: typed inputs, ordered steps, and the named outcomes it can end
with. A suite runs procedures with specific inputs and checks the outcome
each case expects. The format is described in the
[evolution plan](design/evolution-plan.md), section 8.

`dart validate` checks definitions, `dart run` runs a procedure, on the
local machine or against an [environment](#environments) of containers,
VMs and remote hosts, and `dart test` runs a suite's cases. Legacy suites
(`dart -c suite.yaml`) are unchanged and are checked with `--check`.

The published JSON Schema, for editors and other tools, is
[`schema/procedure-v1.json`](schema/procedure-v1.json). The schema checks
structure only. `dart validate` also checks references, step order and the
outcome rules.

## Validating

```bash
dart validate ./procedures            # a directory, searched recursively
dart validate login.yaml suite.yaml   # files
dart validate --format json ./procedures
```

- **Types:** action and assertion types are checked against this build:
  an unknown type is a warning, and a known type's parameters are
  checked. An assertion that cannot read the result it would judge, such
  as `cli.exit_code` on an `http.request` or script step, is an error,
  reported exactly as `dart run` reports it.
- **Directories:** in a directory, `dart validate` reads every `*.yaml` and
  `*.yml` file that declares `kind: procedure`, `kind: suite` or
  `kind: environment`, or that has
  `version: 1`, so a misspelt or missing kind is reported rather than
  skipped. Other YAML files are skipped: legacy suites, compose files
  (`version: "3"`) and Kubernetes manifests. Hidden directories are
  skipped. An empty file is skipped with a warning. A directory with no
  definitions at all gives the warning "no procedures or suites found".
- **Files:** a file named on the command line must be a procedure, a
  suite or an environment.
- **Environments:** an environment's nodes, docker and lxd blocks get the
  checks `dart -c --check` makes; see [Environments](#environments).
- **Only the paths given are read.** A suite whose procedures live in
  other files needs those files, or their directory, on the command line.
- **Output:** one line per problem, as `path:line:col: error|warning:
  message`, then a summary line. The summary counts environments too,
  when there are any: `valid: 3 procedures, 1 suite, 2 environments; 0
  errors, 0 warnings`.

  ```text
  login.yaml:18:14: error: decide of step "submit" names outcome "locked", which is not defined (outcomes: invalid-credentials)
  invalid: 1 procedure, 0 suites; 1 error, 0 warnings
  ```

  With `--format json` the result is one JSON object: `valid`,
  `procedures`, `suites`, `environments`, `errors`, `warnings` and
  `issues`. Each issue has
  `file`, `line`, `column`, `severity` and `message`.
- **Exit codes:** `0` when there are no errors (warnings are allowed), and
  `2` for invalid definitions or a usage error.

Warnings flag things that may be intentional:

- a `requires:` entry that names no loaded procedure;
- an outcome no step decides.

## Running a procedure

```bash
dart run login.yaml --input user=ada            # a file
dart run auth.login --path ./procedures         # an id, found under --path
dart run login.yaml --format json               # the result as JSON
dart run login.yaml --expect-outcome locked     # a run that must end locked
dart run deploy.yaml --env lab.yaml             # against an environment
dart run deploy.yaml --env lab.yaml --resume dart-artifacts/run-1#configured
                                                # resume after a checkpoint
```

| Flag | Meaning |
|---|---|
| `--input name=value` | A procedure input; repeatable. The value is converted to the input's type: `integer`, `number`, or `boolean` (`true` or `false` only). Everything after the first `=` is the value. Inputs not given take their defaults; a missing required input is an error. |
| `--env file\|id` | Run against an [environment](#environments): a `kind: environment` file, or its id, looked up under `--path`. Its nodes are set up before the first step and cleaned up after the last. |
| `--cleanup created\|none\|all` | What to remove when the run ends (default `created`). Needs `--env`. See [Cleanup](#cleanup). |
| `--resume dir[#name]` | Resume after the checkpoint `name` (default: the last one taken) of the run recorded in `dir`, against the same `--env`. Needs `--env`. See [Checkpoints and resume](#checkpoints-and-resume). |
| `--env-value name=value` | The value of `{{env.name}}`; repeatable. It overrides the environment's value of the same name. |
| `--secrets file` | A YAML file of `name: value` secrets for `{{secret.name}}`. |
| `--path dir` | Where to look for a procedure given by id (default `.`). |
| `--expect-outcome name` | The outcome the run must end with to pass (default: the procedure's default outcome). It must be one of the procedure's outcomes, or the run is refused (exit `2`); a procedure without an `outcomes` block has only `success`. See [Outcomes](#outcomes). |
| `--artifacts-dir dir` | The run record's directory, which must be new or empty: a directory that already holds files is refused (exit `2`). The default is `dart-artifacts/<run id>/`. See [Run record](#run-record). |
| `--format text\|json` | Output format (default `text`). |
| `--color auto\|always\|never` | Colour in text output (default `auto`: on a terminal, unless `NO_COLOR` is set). |
| `-v`, `--verbose` | Show the full stdout and stderr, or response body, of a step that fails. |
| `--non-interactive` | Never ask a person: manual steps are blocked. A run is also non-interactive when stdin or stdout is not a terminal. See [Manual steps](#manual-steps). |
| `--operator name` | Who confirms manual steps (default: the OS user name). |
| `--answers file` | Confirm manual steps from a YAML file, as an agent. Needs `--allow-agent-confirmation`. |
| `--allow-agent-confirmation` | Allow `--answers` to confirm manual steps. Without it, `--answers` is refused (exit `2`). |

Giving the same `--input` or `--env-value` twice is an error.

What happens, in order:

1. **Validation.** The procedure is validated as by `dart validate`, and
   its action and assertion types must exist in this build. Problems are
   printed in the `dart validate` format, and nothing runs.
2. **Run record.** The run directory is created. If it cannot be, nothing
   runs (exit `5`); if it already holds files, nothing runs (exit `2`).
3. **Pre-flight.** The inputs are bound, every `input`, `env`, `secret`
   and `os` reference in the procedure is resolved, and every `cli.exec`
   and script `target` is checked, including one given by a reference such as
   `{{input.node}}`. Problems, such as a missing required input, an
   unset `env` value, a missing secret, an unreadable secrets file, a
   target the environment does not define, or an `env.nodes` reference
   to a node it does not define, are reported all together, and nothing
   runs (exit `2`). Nothing has been created yet. The refused run is
   still recorded, with completion `refused`.
4. **Environment setup**, with `--env`: its platforms, then its nodes.
   If setup fails, the steps are skipped and the run's status is
   `error` (exit `5`); what was created is still cleaned up.
5. **Steps.** The steps run in order. The first step that fails or errors
   ends the run, and the steps after it are skipped. A decision point can
   end the steps early with an outcome; when they all pass, the default
   outcome's assertions run as a final check. See [Outcomes](#outcomes).
   Everything is recorded in the run directory as it happens.
6. **Cleanup** of the environment, however the run ended: a failed step,
   an error, an outcome, or Ctrl-C. See [Cleanup](#cleanup).

`dart run` on a suite is refused: run suites with
[`dart test`](#suites-and-dart-test).

### A worked example

[`examples/procedures/local-hello.yaml`](../examples/procedures/local-hello.yaml)
prints a JSON greeting, reads a value out of it, and uses that value in
the next step:

```yaml
version: 1
kind: procedure
id: examples.local-hello
title: Greet someone and check the greeting

inputs:
  name: { type: string, default: world }
  times: { type: integer, default: 2 }

steps:
  - id: greet
    title: Print a JSON greeting
    action:
      type: cli.exec
      command: >
        printf '{"greeting": "hello, %s", "length": %d}\n' "$NAME" "${#NAME}"
      env:
        NAME: "{{input.name}}"
    assert:
      - type: cli.exit_code
        value: 0
      - type: output.equals
        path: $.greeting
        value: "hello, {{input.name}}"
    outputs:
      greeting: $.greeting          # read from stdout, which is JSON

  - id: repeat
    title: Repeat the greeting
    action:
      type: cli.exec
      command: "for i in $(seq {{input.times}}); do echo '{{steps.greet.outputs.greeting}}'; done"
    assert:
      - type: cli.line_count
        value: "{{input.times}}"
      - type: cli.contains
        value: "hello, {{input.name}}"
```

```text
$ dart run examples/procedures/local-hello.yaml --input name=Ada --input times=3
examples.local-hello Greet someone and check the greeting

  ✓ greet  Print a JSON greeting  2ms
      ✓ cli.exit_code (0)
      ✓ output.equals ($.greeting equal to "hello, Ada")
  ✓ repeat  Repeat the greeting  4ms
      ✓ cli.exit_code (implicit, exit code 0)
      ✓ cli.line_count (3)
      ✓ cli.contains ("hello, Ada")

passed in 7ms: 2 passed; outcome success
run-20261215T030041Z-142127 recorded in dart-artifacts/run-20261215T030041Z-142127
```

Each step gets `✓` (passed), `✗` (an assertion failed), `!` (an error,
such as a command that could not run) or `-` (skipped), with its
assertions below it. The `repeat` step makes no assertion about its exit
code, so it gets the implicit one. When an assertion fails, its line
says what was expected and what was found:

```text
  ✗ repeat  Repeat the greeting  5ms
      ✓ cli.exit_code (implicit, exit code 0)
      ✗ cli.line_count: expected 5, got 2
      ✓ cli.contains ("hello, world")

failed in 8ms: 1 passed, 1 failed
```

The last line is the run's ID and its [run record](#run-record). With
`--format json` the output is one JSON object: `run_id`, `run_dir`, `procedure`, `title`, `status`, `outcome`,
`started`, `ended`, `duration_ms`, `inputs`, `steps`, and, with
outcomes, `assertions` (the default outcome's final check) and `decision`
(see [Outcomes](#outcomes)). Each step has
`id`, `title`, `status`, `action` (its `type`, `status`, `error`,
`duration_ms` and `observation`: what the command printed or the server
returned), `assertions` (`index`, `type`, `status`, `expected`, `actual`,
`message`, and `implicit` for the implicit one) and `outputs`.

[`examples/procedures/http-check.yaml`](../examples/procedures/http-check.yaml)
checks an HTTP API whose address comes from `--env-value` and whose token
is a secret:

```bash
DART_SECRET_API_TOKEN=... dart run examples/procedures/http-check.yaml \
  --env-value api_url=http://localhost:8080 --input name=campus
```

### Secrets

`{{secret.name}}` is read from the `--secrets` file, then from the
environment variable `DART_SECRET_<NAME>`: the name in upper case, with
`.` and `-` turned into `_` (`api_token` is `DART_SECRET_API_TOKEN`).
Secrets and the values of `secret` inputs are replaced with `***`
everywhere `dart run` reports them: the console, the JSON result, errors,
and the recorded output of commands and responses. Their percent-encoded
and JSON-escaped forms are replaced too, as URLs and JSON bodies carry
them in those forms.

Every secret a run could read is redacted, whether or not the procedure
references it: each value in the `--secrets` file, and each
`DART_SECRET_*` variable in DART's environment. A secret can reach output
without a reference, typed in as an `--operator` name, in a manual step's
evidence, or printed by a command or script that read it from its
environment. `dart test` does the same for the whole suite. Short or
common values make poor secrets: `***` replaces every occurrence of
them, wherever they appear.

**Credentials in HTTP headers are masked.** Whatever a run records of
an HTTP request or response, in `results.json`, the events, `junit.xml`
and `api/`, shows the values of `Authorization`, `Proxy-Authorization`,
`Cookie` and `Set-Cookie` headers as `***`, whether they came from a
secret or not, with or without a [session](#sessions). `Authorization`
and `Proxy-Authorization` become `***`; `Cookie` keeps each cookie's
name, `sid=***; theme=***`; and `Set-Cookie` keeps the cookie's name and
attributes, `sid=***; Path=/; HttpOnly`. The assertions judge the real
values, in a session too, and what they show of them is masked: a
failing `http.header`, or a `json.*` assertion reading `from: response`,
shows `sid=***`. Other headers are recorded
as they are, apart from secrets. A token or cookie that a server echoes
in a response body is not masked, unless it is a secret.

A secret placed in a URL is not URL-encoded for you: one containing `&`,
`/` or `#` is split by the server, and the pieces cannot be redacted.
Encode such a secret before it goes into a URL, or send it in a header.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Every step passed, and the run ended with the expected outcome. |
| `1` | An assertion failed, or the run ended with an outcome other than the expected one: `ended with outcome quota-exceeded (expected success)`. |
| `2` | A usage error, an invalid definition, a run directory that is not empty, an unknown `--expect-outcome`, or a problem pre-flight found, such as a `--resume` that cannot go ahead. Nothing ran. A run pre-flight refused only because its browser helper could not start (no Node, or no Playwright that will do) exits `5` instead, as nothing in the definition or its inputs is wrong; nothing ran either. |
| `3` | `unclassified`: a decision point where nothing passed, or a script's claim or a manual step's answer reached an outcome whose assertions did not pass. |
| `4` | `incomplete`: a manual step was blocked, because nobody could answer or no answer came in time. |
| `5` | An action or infrastructure error, such as a command that timed out, a request that could not connect, a script that exited non-zero or printed no JSON object, a script's claim of an outcome its step does not decide, or an output that could not be read; two sets passing at once at a decision point; the environment could not be set up; the run was interrupted (Ctrl-C); or the run record could not be created or written. A run that would otherwise exit `0` exits `5` when its environment could not be cleaned up; a run that already failed keeps its code, and the cleanup failure is reported with it. |

A procedure that reaches a non-default outcome does not pass by default,
so a CI job running `dart run` cannot mistake "quota exceeded" for
success; pass `--expect-outcome` when that outcome is the one you want.

## Run record

Every `dart run` writes a self-contained record of the run to its run
directory, `dart-artifacts/<run id>/` unless `--artifacts-dir` names
another. The record is written as the run goes, and is finished even
when a step fails, the run is interrupted with Ctrl-C, DART hits an
internal error, or pre-flight refuses the run. A usage error or an
invalid definition stops `dart run` before there is a run, and writes
nothing.

```text
dart-artifacts/run-20261215T030041Z-142127/
├── manifest.json        what the run was, and every file in the record
├── events.jsonl         what happened, one event per line
├── results.json         the result, as dart run --format json prints it
├── junit.xml            the result for CI test panels
├── environment.json     with --env: the environment's nodes, their types and facts
├── checkpoints/
│   └── <name>.json      what a checkpoint step saved, for --resume
├── definitions/
│   └── examples/procedures/local-hello.yaml   the procedure, those it requires, their scripts, and the environment
├── api/
│   └── <step id>.json   each HTTP request a step sent, and its response
├── logs/
│   ├── <step id>.stderr.log   what a script step's script wrote on stderr
│   └── browser-helper.log     the browser helper's log, when a step used a browser
├── screenshots/
│   ├── <step id>-<name>.png   a step's capture.screenshot
│   └── <step id>-failure.png  the page of a browser step that failed
├── console/
│   └── <step id>-failure.txt  the screen of a console step that failed, redacted
├── browser/
│   ├── <step id>-dom.html     the DOM of a browser step that failed, redacted
│   ├── console.jsonl          what the pages logged, and their errors
│   ├── network.jsonl          the requests the pages made
│   └── <session>-trace.zip    a browser session's Playwright trace, when it keeps one
└── files/
    └── <step id>/       files the step captured
```

`files/` exists only when a step captured something, `logs/` only when a
script wrote on stderr or a step used a browser, `api/` only when a step
sent an HTTP request, `screenshots/` and `browser/` only when a step
used a browser, `console/` only when a console step failed, and
`checkpoints/` only when a run took a
[checkpoint](#checkpoints-and-resume): see [What is
recorded](#what-is-recorded) and [Console](#console).

**Secrets never reach the record.** Everything written passes through
the same redaction as the console, including the copies of definitions
and the text files steps capture, which are redacted as they are stored.
A secret in a captured file's name is replaced with `***` too, with a
warning. A binary file cannot be redacted: it is stored as it is, marked
`"sensitivity": "unredacted-binary"` in the manifest, and `dart run`
prints a warning when the run has secrets. There is no size limit on
captured files yet; text files are read whole to be redacted. Browser
screenshots and traces cannot be redacted either, and are marked
`"sensitivity": "unredacted"`: see [What browser evidence may
contain](#what-browser-evidence-may-contain).

### `events.jsonl`

One JSON object per line, written as each event happens. Every event
has `schema_version` (1), `run_id`, `seq`, `time`, `type`, `procedure`
and `artifacts` (the files the step stored so far, on `action.completed`
and `step.finished`), and, where they apply, `step`, `action`,
`assertion`, `index`, `implicit`, `status`, `duration_ms`, `message`,
`outcome` (on an outcome's assertions and `then:` steps), `attempt`
(on `script.attempt`) and `session` (on the session events).

| Type | When |
|---|---|
| `run.started` | The run starts. |
| `environment.setup.started` | With `--env`: the environment's setup starts. |
| `environment.setup.finished` | Its setup ended: `status` is `passed`, `error` or `canceled`, `message` the error, and `value` the items: each platform and node with its `kind`, `name`, `action` and `status`. |
| `step.started` | A step starts; `message` is its title. |
| `manual.confirmed` | A manual step was confirmed: `value` is the confirmation. |
| `manual.blocked` | A manual step was blocked: `message` says why. |
| `script.attempt` | One try of a script step's script, sent as soon as the try ends: `attempt` counts from 1; `status` is `retry` for a try that will be retried, else the action's `passed` or `error`. |
| `action.completed` | The step's action ended: `status` is `passed` or `error`. |
| `assertion.completed` | An assertion was judged; `index` is its place in `assert:`, `-1` for an implicit check. |
| `output.extracted` | An output was read: `output` is its name, and `value` its value when short. |
| `decision.started` | A decision point starts weighing its sets. |
| `decision.round` | A round of a polling decision, with which sets passed in `message`; only a decision with a live assertion polls. |
| `decision.continued` | The step's own assertions passed: the run continues. |
| `outcome.reached` | An outcome was reached: `outcome` names it. Also sent, with no `step`, when the main steps finish and the run reaches the default outcome. |
| `decision.unclassified` | Nothing passed: `message` lists each set's passing and failing assertions. |
| `decision.ambiguous` | More than one set passed in the same round. |
| `step.warning` | Something about a step a person should know that does not change how it ended, in `message`: a secret typed into a field that shows it, or [browser evidence](#what-is-recorded) that could not be taken. `dart run` and `dart test` print it on stderr too. |
| `step.finished` | A step ended, or was skipped. |
| `session.opened` | A step used a [session](#sessions) for the first time, which opened it: `session` names it, `step` is the step, and `value` is `{"kind": "http"}`. |
| `session.closed` | A session was closed, after the last step and before the environment's cleanup, however the run ended: `status` is `closed`, or `error` with why in `message`. |
| `environment.cleanup.started` | The environment's cleanup starts, after the last step. |
| `environment.cleanup.finished` | Its cleanup ended, as `environment.setup.finished`; what `--cleanup` kept has status `kept`. |
| `run.finished` | The run ended: `status` is the run's status. |

```json
{"schema_version":1,"run_id":"run-20261215T030041Z-142127","seq":3,"time":"2026-12-15T03:00:41.926978073Z","type":"action.completed","procedure":"examples.local-hello","step":"greet","action":"cli.exec","status":"passed","duration_ms":2,"artifacts":[]}
```

### `results.json`

The run's result, exactly as `dart run --format json` prints it (see
[A worked example](#a-worked-example)), including `run_dir`. A run that
opened [sessions](#sessions) lists them in `sessions`, in the order they
opened, each with its `name`, `kind`, the `step` that opened it and, if
it failed to close, `error`. A run that opened none has no `sessions`
key. A step that left [browser evidence](#what-is-recorded) lists it in
its `evidence`: each file's `kind` (`screenshot` or `dom`), `name` (the
screenshot's, or `failure`, or `page`), `path` in the record, `session`,
and the page's `url` and `title` when it was taken.

### `junit.xml`

One `<testsuite>` for the procedure and one `<testcase>` per step, named
`<step id>: <title>`, with the procedure's id as `classname`. An
outcome's `then:` steps are named `<outcome>/<step id>: <title>`, and the
default outcome's final check, when it has assertions, is a testcase
`<outcome>: final check`. A failed
step has a `<failure>` listing each failed assertion's expected and
found values; a step that errored or was unclassified has an `<error>`
with its error; a skipped step is `<skipped/>`. A blocked manual step is
`<skipped message="blocked: needs a person">` with why: it did not run to
the end, but it did not break either, and the run's exit code, `4`,
still fails the job.

```xml
<testsuite name="examples.local-hello" tests="2" failures="1" errors="0" skipped="0" time="0.008" timestamp="2026-12-15T03:00:41Z">
  <testcase name="greet: Print a JSON greeting" classname="examples.local-hello" time="0.002"></testcase>
  <testcase name="repeat: Repeat the greeting" classname="examples.local-hello" time="0.005">
    <failure message="checks failed">cli.line_count: expected 5, got 2</failure>
  </testcase>
</testsuite>
```

### `manifest.json`

```jsonc
{
  "manifest_version": 2,
  "kind": "procedure",                // or suite, for dart test's record
  "run_id": "run-20261215T030041Z-142127",
  "procedure": "examples.local-hello",
  "started": "2026-12-15T03:00:41.924110477Z",
  "ended": "2026-12-15T03:00:41.932566349Z",
  "status": "passed",                 // as in results.json
  "outcome": "success",
  "completion": "completed",          // completed, canceled (Ctrl-C), interrupted (internal error) or refused (pre-flight)
  "dart": { "version": "v0.9.0", "commit": "62b0428", "build_date": "2026.12.14_101500" },
                                      // a build without stamped versions (go build, go run) records
                                      // the commit, and "dirty", from Go's build information
  "host": { "os": "linux", "arch": "amd64" },
  "definitions": [{                   // the procedure, then the loaded procedures it requires, and
                                      // the scripts they run, with kind script and the script's
                                      // path as the definition names it as id
    "path": "examples/procedures/local-hello.yaml",   // also its place under definitions/
    "id": "examples.local-hello",
    "kind": "procedure",
    "sha256": "1878…",                // of the file as it was read
    "git": {                          // left out outside a git repository
      "commit": "62b0428fecf20f8675e4e62ff1d73b458d2e8d60",
      "dirty": true,                  // a tracked file had uncommitted changes; untracked files don't count
      "path": "examples/procedures/local-hello.yaml"
    }
  }],
  "inputs": { "name": "Ada", "times": 2 },   // secret inputs show as ***
  "env_values": {},                   // the env values: the environment's, with --env-value over them
  "environment": {                    // with --env
    "id": "lab",
    "path": "environments/lab.yaml",  // as in definitions
    "sha256": "3b1c…",
    "git": { "commit": "…", "dirty": false, "path": "environments/lab.yaml" },
    "nodes": [{ "name": "app", "type": "lxd" }],
    "cleanup_mode": "created"
  },
  "secrets": [],                      // the names of the secrets used, never their values
  "sessions": [{ "name": "app", "kind": "http" }],   // the sessions the run opened; left out when none
  "drivers": [{                       // the drivers the run started; left out when none
    "name": "playwright",
    "version": "1.65.2",
    "package": "playwright",          // or playwright-core
    "runtime": "node 22.12.0",
    "protocol": 1,                    // of DART's browser helper
    "helper_sha256": "c97c…",
    "browsers": [{ "engine": "chromium", "version": "140.0.7339.16" }]
  }],
  "files": [{                         // every file in the record but the manifest
    "path": "files/make/report.txt",
    "kind": "file",                   // record, definition, script, log, api, file, screenshot, dom or trace
    "source": "execute",              // dart for the record's own files
    "sha256": "…",
    "size": 1832,
    "media_type": "text/plain; charset=utf-8",
    "step": "make",
    "sensitivity": "redacted"         // or unredacted-binary, or unredacted: a screenshot or a trace
  }]
}
```

Legacy suites (`dart -c`) keep writing version 1 manifests, unchanged.

### `api/`

Each `http.request` writes `api/<step id>.json`: the request as it was
sent and the response it got. A step that sends more than one request
writes `api/<step id>-2.json` and on for the others. Every file is
listed in the manifest with `"kind": "api"`, its `sha256` and
`"media_type": "application/json"`, and in the step's events'
`artifacts`.

```jsonc
{
  "step": "sign-in",
  "session": "app",                     // when sent in a session
  "request": {
    "method": "POST",
    "url": "http://127.0.0.1:8088/login?lang=en",   // as resolved: base_url and query applied
    "headers": { "Authorization": ["***"], "Content-Type": ["application/x-www-form-urlencoded"] },
    "body": { "text": "password=***&username=admin", "size": 48 }
  },
  "response": {                         // null when no response came; error says why
    "status": 200,
    "url": "http://127.0.0.1:8088/deployments",     // where followed redirects ended, when elsewhere
    "headers": { "Content-Type": ["text/html; charset=utf-8"], "Set-Cookie": ["sid=***; Path=/"] },
    "body": { "text": "<!DOCTYPE html>…", "size": 1926 }
  },
  "error": "…",                         // when the request failed
  "duration_ms": 3
}
```

Headers keep every value. A body is kept as text up to 1 MiB: a longer
one is cut there, with `"truncated": true` and its full `size`, and a
binary one is not kept, only `"binary": true` and its `size`. A body is
`null` when there was none. Credentials in headers are masked and
secrets redacted, as everywhere in the record (see [Secrets](#secrets)).

### Files from steps

A `cli.exec` command finds an empty directory in `DART_ARTIFACTS_DIR`,
also exported as `DART_ARTIFACT_DIR`. Whatever it leaves there is stored
in `files/<step id>/`, keeping its path:

```yaml
- id: diagnostics
  title: Collect diagnostics
  action:
    type: cli.exec
    command: journalctl -u myservice > "$DART_ARTIFACTS_DIR/myservice.log"
```

On the local machine the directory is a temporary one, collected when
the command ends. A step's `capture.files` names more files to store, by
glob pattern, looked for on the step's target (for `http.request`, on
the machine DART runs on); each is stored by its base name. Patterns can
use references, as in `{{os.LOG_DIR}}/{{input.service}}/*.log`: `input`,
`env`, `secret` and `os` references are resolved in pre-flight, so a
missing one refuses the run, and `steps` references when the step runs.
A pattern that matches nothing fails the step (exit `1`) with a `capture.files`
check naming the pattern, as the `artifacts` option does in legacy
suites:

```yaml
  capture:
    files: [/var/log/myservice/*.log]
```

`capture.screenshot` takes a picture of a browser page: see
[Screenshots](#screenshots).

## Outcomes

A procedure names the results it can end with in its `outcomes:` block
(the rules for writing one are in
[Outcomes and decisions](#outcomes-and-decisions)). A run always ends
with at most one outcome, and the outcome is separate from the run's
status: a run can reach `quota-exceeded` and pass, or reach it and fail
because a check after it failed.

- **Decision points.** After the action of a step with `decide:`, DART
  evaluates the step's own assertions and the assertions of every
  outcome it lists, together. A set passes when all its assertions pass.
  The step's own assertions passing means the run continues, and its
  action's implicit check (such as `cli.exec`'s exit code 0) counts
  only for them. An outcome's assertions passing means that outcome.
- **Nothing passes:** the run is `unclassified`, with no outcome (exit
  `3`). That is never a passing negative test. The step's error, and
  the console, list each set with the assertions that passed and failed.
- **More than one set passes at once:** an error in the definition
  (exit `5`), naming the sets.
- **Polling.** An assertion that looks at the system rather than at the
  step's result, such as one on a browser page, is *live*: looking
  again can give another answer. A decision with a live assertion
  evaluates its sets every 500ms until one passes or the timeout
  (`decide: { outcomes: [...], timeout: 45s }`, then
  `defaults.decide_timeout`, then 30s) runs out. Every assertion
  available today reads the step's result, which does not change, so
  a decision is made in one round, at once, without waiting out the
  timeout. The action never runs again.
- **Reaching an outcome** ends the main steps: the steps after the
  decision point are skipped, and the outcome's `then:` steps run, in
  order, under the same rule (the first that fails or errors ends them).
  The run's status is `passed` when they all pass, `failed` when one
  fails, and `error` when one errors.
- **The default outcome** is reached when the main steps all pass. Its
  assertions, if it has any, then run once, as the final check, against
  the last step's result; the run ends with the default outcome, and
  fails if the check does. A step that fails before then means the run
  ends with no outcome.

### Example: a deployment limit

[`examples/procedures/outcomes.yaml`](../examples/procedures/outcomes.yaml)
creates a deployment, a file served by a small web server, unless the
deployment limit is reached:

```yaml
outcomes:
  created:
    default: true
    assert:                     # the final check, on the last step's response
      - { type: json.contains, path: "$.name", value: "{{input.name}}" }
  quota-exceeded:
    assert:
      - { type: cli.contains, value: deployment limit reached }
    then:
      - id: no-partial-deployment
        title: Confirm no partial deployment was left behind
        action: { type: cli.exec, command: 'test ! -e "{{input.dir}}/{{input.name}}"' }

steps:
  - id: create
    title: Create the deployment
    action: { type: cli.exec, command: ... }   # prints "created <name>" or "deployment limit reached"
    decide: [quota-exceeded]
    assert:
      - { type: cli.contains, value: created }
  - id: verify
    title: Check the API serves the deployment
    action: { type: http.request, url: "{{env.api_url}}/{{input.name}}" }
    assert:
      - { type: http.status, value: 200 }
```

```bash
mkdir -p /tmp/dart-deployments
python3 -m http.server 8000 --directory /tmp/dart-deployments &
dart run examples/procedures/outcomes.yaml \
  --env-value api_url=http://localhost:8000 --input name=branch --input limit=0
```

```text
examples.outcomes Create a deployment within the deployment limit

  ✓ create  Create the deployment  10ms
      → outcome quota-exceeded
        the step's own assertions did not pass
          ✗ cli.exit_code (implicit, exit code 0): expected exit code 0, got exit code 1
          ✗ cli.contains: expected output containing "created", got deployment limit reached
        outcome quota-exceeded passed
          ✓ cli.contains ("deployment limit reached")
  - verify  Check the API serves the deployment  skipped
  ✓ quota-exceeded/no-partial-deployment  Confirm no partial deployment was left behind  2ms
      ✓ cli.exit_code (implicit, exit code 0)

passed in 14ms: 2 passed, 1 skipped; ended with outcome quota-exceeded (expected created)
```

The run passed, but it exits `1`: it did not end with the default
outcome. With `--expect-outcome quota-exceeded` the same run exits `0`.
Without `--input limit=0`, the deployment is created, `verify` runs, and
the final check reads the response.

### In the result

`results.json` and the `--format json` output carry `outcome`, and:

- `decision`: how the run reached its outcome. `result` is `outcome`
  (with the `step` that decided it), `completed` (the default outcome),
  `unclassified`, `ambiguous`, or `error` when an assertion could not be
  evaluated or the run was canceled (each with the `step` and a
  `message`).
- `assertions`: the default outcome's final check, each tagged with its
  `outcome`.
- On a step with `decide:`, `decision`: its `result` (`continue`,
  `outcome`, `unclassified`, `ambiguous` or `error`), `outcome`, `timeout_ms`,
  `live`, and `rounds`, each with `round`, `at_ms` and the `sets` weighed:
  `set` (`continue` for the step's own, otherwise the outcome's name),
  `passed`, and its `assertions`. The step's `assertions` are those of
  the last round, every set's.
- On a `then:` step, `outcome`: the outcome it belongs to.

## Suites and `dart test`

```bash
dart test examples/procedures/outcomes-suite.yaml --path examples/procedures \
  --env-value api_url=http://localhost:8000
dart test examples.outcomes-suite --path examples/procedures --case over-limit
```

`dart test` runs a suite's cases (the rules for writing one are in
[Suites](#suites)). Each case runs its procedure with the case's inputs,
as `dart run` would, and **passes only when the run's status is `passed`
and it ends with the outcome the case expects**: `expect.outcome`, or the
procedure's default outcome. A case's verdict is `pass` or `fail`; its
`status` says how its run ended. Every case runs, whatever the others
do.

| Flag | Meaning |
|---|---|
| `--case id` | Run only this case; repeatable. |
| `--resume dir[#name]` | Resume the one case `--case` names after its checkpoint, from the suite's record in `dir` (its `cases/<case id>` record is used) or from the case's own record. Needs exactly one `--case`, and `--env`; otherwise it is refused (exit `2`). See [Checkpoints and resume](#checkpoints-and-resume). |
| `--env`, `--cleanup`, `--env-value`, `--secrets`, `--path`, `--format`, `--color`, `-v` | As for `dart run`. `--path` is where the cases' procedures are found, and where a suite given by id is looked up. `-v` also shows each case's steps. |
| `--artifacts-dir dir` | The suite's run record (default `dart-artifacts/<run id>/`). |

`--input` is refused: case inputs come from the suite. So is
`--expect-outcome`: each case says what it expects.

What happens, in order:

1. **Validation** of the suite and the procedures its cases run, as by
   `dart validate`.
2. **Suite pre-flight.** Every `env`, `secret` and `os` reference in the
   cases' inputs is resolved, and the secrets file read. If any cannot
   be, no case runs and the suite is refused (exit `2`); the refused
   suite is recorded. A secret given to a case's input is redacted
   everywhere, like any other.
3. **Environment setup**, once for the suite, with `--env`. If it fails,
   no case runs: every case is recorded with status `error` and the
   setup's error (exit `5`).
4. **Cases**, in the suite's order, all against the same environment.
   Each case's procedure has its own pre-flight; a case it refuses is
   recorded as refused, with status `error`, and the next case runs.
5. **Cleanup** of the environment, once, after the last case, however
   the suite ended.

Ctrl-C cancels the running case; the cases after it are recorded with
status `canceled`, verdict `fail` and no run directory, and the suite's
record is finished (exit `5`).

```text
testdata.outcomes Outcomes, including a case that expects the wrong one

  ✓ within-limit  examples.outcomes  outcome created  passed  34ms
  ✓ over-limit  examples.outcomes  outcome quota-exceeded  passed  36ms
  ✗ wrong-expectation  examples.outcomes  outcome quota-exceeded (expected created)  passed  31ms
      run record: dart-artifacts/run-20261215T032420Z-41e87f/cases/wrong-expectation

failed in 103ms: 2 passed, 1 failed
run-20261215T032420Z-41e87f recorded in dart-artifacts/run-20261215T032420Z-41e87f
```

### `dart test` exit codes

The first that applies:

| Code | Meaning |
|---|---|
| `2` | A usage error, an invalid definition, a run directory that is not empty, or a reference in the cases' inputs that cannot be resolved. No case ran. |
| `5` | A case errored or was refused, the environment could not be set up, the suite was canceled, or a run record could not be written; or the environment could not be cleaned up, when every case passed. |
| `4` | A case is incomplete. |
| `3` | A case is unclassified. |
| `1` | A case failed, or ended with an outcome it did not expect. |
| `0` | Every case passed. |

### The suite's record

```text
dart-artifacts/run-20261215T032420Z-41e87f/
├── manifest.json        "kind": "suite"; the cases, and the suite's own files
├── events.jsonl         suite.started, case.started, case.finished, suite.finished
├── results.json         the suite's result, as dart test --format json prints it
├── junit.xml            one testcase per case
├── environment.json     with --env, as for dart run; the cases' records have none
├── definitions/         the suite, the procedures its cases ran, and the environment
└── cases/
    └── <case id>/       the case's own run record, as dart run writes it
```

`results.json` has the suite's `run_id`, `suite`, `title`, `status` (the
worst of its cases'), `started`, `ended`, `duration_ms`, `run_dir`, and
`cases`, each with `id`, `procedure`, `expected_outcome`, `outcome`,
`status`, `verdict`, `refused`, `error`, `duration_ms`, `run_id` and
`run_dir`. The manifest lists the cases with their record's directory,
relative to the suite's; its `files` are the suite's own, and each case's
manifest lists the case's.

## Environments

An environment says where a procedure runs: the containers, VMs and
remote hosts it needs, and the values that differ from one place to
another. It is its own file, so one procedure runs against a laptop, a
lab and staging without change:

```bash
dart run examples/procedures/environment-reach.yaml --env examples/environments/lxd.yaml
dart run deploy.yaml --env lab --path ./definitions   # by id
dart test smoke-suite.yaml --env lab.yaml             # every case against one environment
```

```yaml
version: 1
kind: environment

id: lxd
title: An Ubuntu container on LXD

lxd:
  project:
    name: dart-procedures

nodes:
  - name: app
    type: lxd
    options:
      image: ubuntu:noble

values:
  marker: /root/dart-environment-marker
  api_token: "Bearer {{secret.api_token}}"
```

| Key | Meaning |
|---|---|
| `version`, `kind`, `id` | Required: `1`, `environment`, and the environment's id. |
| `title`, `description` | Optional text. |
| `nodes` | The nodes, written exactly as in a legacy suite: `local`, `ssh`, `docker`, `docker-compose`, `lxd` and `lxd-vm`, with their options and `facts`. |
| `docker`, `lxd` | The platforms the nodes need, exactly as in a legacy suite: networks, images, projects, profiles. |
| `values` | Names and values for `{{env.<name>}}`: strings, numbers or booleans. |

Examples are in [`examples/environments/`](../examples/environments).

**Checks.** `dart validate` checks an environment file's keys strictly,
like any definition, and checks its `nodes`, `docker` and `lxd` blocks as
`dart -c --check` checks a legacy suite's: node types, duplicate names,
each node type's options, `!!load_from(dir)` includes. It connects to
nothing. A node named `local` must be of type `local`. Write the file as
a block mapping, one top-level key per line.

**References.** `values` may refer to `{{os.X}}` and `{{secret.x}}`,
and nothing else; a secret given to a value is redacted wherever the
value goes. The `nodes`, `docker` and `lxd` blocks may not hold
references: put a setting that changes into `values`. Node credentials
(SSH and sudo passwords, LXD trust tokens) cannot come from secrets yet.

### Values and `--env-value`

`{{env.<name>}}` is the environment's value of that name, unless
`--env-value name=value` gives one: the command line wins, so a run can
change one setting without a new file. A run without `--env` takes its
values from `--env-value` alone. `nodes` is not a value name: it is
where [node facts](#node-facts) are.

### Targets

A step's `target` names one of the environment's nodes. `local`, this
machine, is always a target, unless the environment defines its own
`local` node. A run without `--env` has only `local`. Pre-flight checks
every target, and a target the environment does not define stops the
run before anything is created:

```text
pre-flight: step "deploy": node web is not defined in environment lab (its nodes are app, db, local)
```

### Node facts

`{{env.nodes.<node>.<fact>}}` is a fact about a node, gathered once the
node is set up: what the node's platform reports, plus the node's
configured `facts` commands, as in legacy suites. LXD and Docker nodes
report their addresses: `ipv4` and `ipv6`, the first global address of
each family, and `ipv4.<interface>` for each interface. Pre-flight
checks the node exists; the fact is read when the step runs, and a
missing fact is that step's error. The implicit `local` node has no
facts.

```yaml
  - id: reach
    title: Reach the app node from this machine
    action:
      type: cli.exec
      command: curl -fsS http://{{env.nodes.app.ipv4}}:8080/health
```

`environment.json` in the run record has every node's facts, redacted.

### Cleanup

When the run ends, however it ends, the environment is cleaned up:

| `--cleanup` | Removes |
|---|---|
| `created` (default) | What this run created: the nodes it set up, and the platform resources (networks, projects, profiles) it created. Anything that already existed is left. |
| `none` | Nothing. What was created is listed as kept, for inspection. |
| `all` | Everything the environment defines, including what already existed. |

These are the legacy `--cleanup` modes. Nodes are removed in the reverse
of the order they were set up, then platforms. A node whose setup failed
part-way is removed too. Cleanup tries everything, and reports what it
could not remove.

Ctrl-C during setup stops before the next node or platform (the one
being created is finished first), then cleans up. Ctrl-C during the
steps ends the running step, then cleans up.

Without `--resume`, a later run cannot reuse what `--cleanup none` kept:
its setup fails because the project or instance already exists. Resume
from a [checkpoint](#checkpoints-and-resume) instead, or remove what was
kept by hand (for LXD, `lxc delete --force <instance> --project
<project>`, then `lxc project delete <project>`). After a setup failure,
even `all` removes only what the run set up, as in legacy suites.

```text
examples.environment-reach Reach an environment's node

  environment set up: ✓ lxd platform, ✓ app  17.257s

  ✓ write-marker  Write a marker on the app node  142ms
  ✓ os  Read the app node's OS with a script  366ms
  ✓ reach  Reach the app node from this machine  15ms
  environment cleaned up: ✓ app, ✓ lxd platform  8.954s

passed in 26737ms: 3 passed; outcome success
```

### The lifecycle

1. **Validate** the procedure and the environment. Nothing is created.
2. **Record:** the run directory is created; the environment file is
   copied into `definitions/` and named in the manifest.
3. **Pre-flight:** values, targets and node references are checked.
   Nothing is created.
4. **Environment setup:** platforms, then nodes, then node facts.
   `environment.setup.started` and `environment.setup.finished` record
   each item. A setup failure skips the steps: status `error`, exit `5`.
5. **Steps.**
6. **Cleanup**, always: `environment.cleanup.started` and
   `environment.cleanup.finished`.
7. **Finish:** `results.json` has an `environment` block with the
   setup and cleanup stages, their status, duration and items, and the
   record is closed.

`dart test` sets the environment up once, before the first case, and
cleans it up once, after the last.

### Checkpoints and resume

A `checkpoint` step snapshots some of the environment's nodes, so a later
run can start from there instead of repeating a slow setup:

```yaml
steps:
  - id: install
    title: Install the product (slow)
    script: { run: scripts/install.sh, target: app, idempotent: true, mutates: true, destructive: false }
  - id: installed
    title: Checkpoint the installed node
    checkpoint:
      name: installed     # the snapshots' name
      nodes: [app]        # the environment's nodes to snapshot
      stateful: false     # memory too (default false)
  - id: configure
    title: Configure it
    ...
```

```bash
dart run deploy.yaml --env lab.yaml --cleanup none --artifacts-dir dart-artifacts/first
dart run deploy.yaml --env lab.yaml --resume dart-artifacts/first#installed
```

The first run takes the checkpoint: as a legacy `checkpoint` step does,
it replaces a snapshot of the same name, flushes the guest's filesystems
with `sync` unless `stateful` is set, then snapshots each node in order.
`--cleanup none` keeps the nodes and their snapshots. The run record
gets `checkpoints/<name>.json`, which holds what a resume needs:

- the procedure, environment, run id, the checkpoint's step and place,
  its nodes, and whether it is stateful;
- a digest of every step up to and including the checkpoint;
- a digest of each input's value; secret inputs are named, never hashed;
- every output of the steps before it, redacted. An output that held a
  secret is listed under `unrecorded_outputs`: its value is not saved;
- a digest of each `env` and `os` value those steps refer to, under
  `values`, with the first step that does;
- a digest of each checkpointed node's definition in the environment,
  under `node_definitions`, and of each of its parts (its top-level keys,
  and each key of its `options`), to say what changed.

`--resume dir#name` starts a new run from there. `#name` may be left out
to resume from the last checkpoint the run took. Before anything is set
up, pre-flight refuses the resume (exit `2`, nothing run, the refused run
recorded) when:

- the directory holds no run record (`no run record at <dir>`), the
  record has no such checkpoint, or another procedure took it;
- it was taken against another environment, or the run has no `--env`;
- the checkpoint has moved, or any step up to it was added, removed or
  changed;
- an input differs, or an input became, or stopped being, a secret;
- an `env` or `os` value a step up to the checkpoint refers to has
  changed: `step configure used env.region, which has changed since
  checkpoint installed was taken`;
- the environment's definition of a checkpointed node has changed:
  `node app's definition in environment lab has changed since checkpoint
  installed was taken (changed: options.image)`. The snapshot would bring
  back the old instance, its image, limits and addresses with it, beside
  nodes set up from the new definition;
- a step after it, or an outcome, refers to an output it could not save;
- a node has lost its snapshot, or has snapshots taken after it that
  are not this procedure's later checkpoints (see the [legacy
  rules](cli.md)).

A step's digest covers the step as written, with `{{input.*}}`
references replaced by the inputs' values. References to secrets, to
inputs of type `secret`, and to `env`, `os` and `steps` are hashed as
written, so a secret's value never reaches the record, and a new secret
value does not refuse a resume. A script step's digest covers its
script's file too.

An `env` or `os` value is hashed as its value, so changing it, with
`--env-value` or in the environment's `values:`, refuses the resume. A
value that holds a secret is hashed as its reference alone, so its value
never reaches the record and a new value does not refuse a resume; a
value that becomes, or stops being, a secret does. A node fact,
`{{env.nodes.<node>.<fact>}}`, is the node's own, read from it once it is
set up, and is not compared. A node's definition holds no references
(an environment refuses them), so it is hashed as written.

What may change between the run that took the checkpoint and the
resumed one:

| Change | Resume |
|---|---|
| A step after the checkpoint, or a new one there | Allowed: that is what resuming is for |
| An outcome, or its `then:` steps | Allowed, unless it needs an output the checkpoint could not save |
| An `env` or `os` value only steps after the checkpoint use | Allowed |
| A secret's value | Allowed: never compared |
| The definition of a node the checkpoint did not snapshot | Allowed: the node is recreated from the new definition |
| The environment's `docker` or `lxd` blocks | Allowed: what the first run kept is adopted |
| A step up to the checkpoint, its script, or where the checkpoint is | Refused |
| An input | Refused |
| An `env` or `os` value a step up to the checkpoint uses | Refused |
| The definition of a node the checkpoint snapshotted | Refused |
| The environment's id, or the procedure's | Refused |

The resumed run restores the checkpoint's nodes from their snapshots,
adopts the platform resources the first run kept, and recreates every
other node from scratch, as a legacy `--resume` does. It reloads the
saved outputs, records every step up to and including the checkpoint as
`resumed`, not `passed`, with the outputs it reloaded for it, redacted,
under `outputs`, and runs the steps after it. Its
`manifest.json` and `results.json` link to the original run:

```json
"resumed_from": {
  "run_id": "run-20261216T101500Z-1a2b3c",
  "record": "/home/ada/dart-artifacts/first",
  "checkpoint": "installed",
  "step": "installed"
}
```

```text
  ↷ install  Install the product (slow)  resumed
  ↷ installed  Checkpoint the installed node  resumed
  ✓ configure  Configure it  1204ms

passed in 21877ms: 1 passed, 2 resumed; outcome success
```

In `junit.xml`, a resumed step is skipped with the message `resumed: ran
in the run this one resumed from`. `--cleanup created`, the default,
keeps the resumed nodes, so the same checkpoint can be resumed again.

Sessions start afresh: a browser, HTTP or console session that steps on
both sides of the checkpoint use does not keep what the earlier steps
did in it, such as signing in. The run warns about each such session,
counting a `console.text` or screenshot that reads its step's session
without naming it, and an outcome's assertions, which are judged after
the checkpoint. A console session connects afresh to the restored node,
so its screen is what the snapshot holds: the guest's login shell
survives only a `stateful` checkpoint.

Rules, checked by `dart validate`:

- `checkpoint` is a step kind, like `action`, `manual` and `script`. It
  belongs to the main steps only, not to an outcome's `then:` steps, and
  takes no `assert`, `decide`, `outputs` or `capture`.
- `name` follows the legacy checkpoint rule: letters, digits, `.`, `_`
  and `-`, starting with a letter or digit, at most 63 characters. It is
  a literal, not a reference, and unique in the procedure.
- `nodes` is a non-empty list of literal node names, each named once.
  `local`, this host, cannot be snapshotted.

Pre-flight also refuses (exit `2`) a checkpoint on a node the
environment does not define, or whose type cannot take snapshots: only
`lxd` and `lxd-vm` nodes can.

`dart test --resume` resumes one case, the one `--case` names:

```bash
dart test lab.suite --env lab.yaml --cleanup none --case install --artifacts-dir dart-artifacts/suite
dart test lab.suite --env lab.yaml --case install --resume dart-artifacts/suite#installed
```

The suite's own `manifest.json` and `results.json` carry `resumed_from`
too, with `case` naming the case that resumed; the case's record carries
it without.

## Files

Each file holds one YAML document with one definition:

```yaml
version: 1          # required; the number 1
kind: procedure     # procedure, suite or environment
id: deployments.create
```

- **Strict keys:** unknown keys are errors, unlike in legacy suites.
- **Extension keys:** at the top level of a file, keys starting with `x-`
  are ignored. Use them to hold YAML anchors, which you can then use with
  aliases and merge keys (`<<: *anchor`) anywhere in the file.
- **Unchecked parameters:** this release does not yet check the parameters
  inside an action or assertion.
- **IDs:** procedure, suite, step, outcome and case IDs, and screenshot
  names, use lowercase letters, digits, `.`, `_` and `-`, starting with a
  letter or digit.
- **Durations:** durations are Go durations with a unit (`30s`, `15m`,
  `2h`) and must be positive.

## Procedures

```yaml
version: 1
kind: procedure
id: deployments.create
title: Create a deployment
description: Create a deployment for the 5G core.
tags: [deployment, smoke]

inputs:
  name: { type: string, example: Campus Network }
  password: { type: secret }
  replicas: { type: integer, default: 1, enum: [1, 3, 5] }

requires: [session.authenticated]   # prerequisites
covers: [ui.deployments.create]     # free text, for coverage

defaults:
  decide_timeout: 30s

steps:
  - id: submit
    title: Create the deployment
    action:
      type: browser.click
      target: { role: button, name: Create }
    assert:
      - type: browser.visible
        target: { text: "{{input.name}}" }
```

| Key | Required | Meaning |
|---|---|---|
| `id`, `title` | yes | Stable ID and human-readable title. |
| `description`, `tags` | no | Free text and labels. |
| `inputs` | no | Typed inputs (below). |
| `requires` | no | Prerequisites. An entry that names another loaded procedure is a dependency, and cycles are errors. Any other entry is a warning, and is not checked. |
| `covers` | no | Capabilities the procedure exercises, as free text. |
| `defaults.decide_timeout` | no | How long a decision point waits, unless the step sets its own (default `30s`). |
| `sessions` | no | Named sessions that steps share (see [Sessions](#sessions)). |
| `outcomes` | no | Named results (below). Without it, the procedure has one outcome, `success`. |
| `steps` | yes | At least one step. |

### Inputs

| Field | Meaning |
|---|---|
| `type` | Required: `string`, `integer`, `number`, `boolean` or `secret`. |
| `description` | Free text. |
| `default` | Must match the type. A `secret` cannot have one. |
| `example` | Must match the type. |
| `required` | Defaults to true when there is no default, false otherwise. |
| `enum` | The allowed values, which must match the type. A `secret` cannot have one. The default and example must be in it. |

### Steps

Every step has an `id` and a `title`, and exactly one of `action`,
`manual`, `script` or `checkpoint`. Step IDs are unique across the whole procedure,
`then:` steps included.

| Key | Meaning |
|---|---|
| `id`, `title`, `description` | Identity and the text documentation renders. |
| `action` | `{type: <dotted.name>, ...}`. The other keys are parameters, and the type defines what they mean, `target:` included. |
| `manual` | A step a person carries out (below). |
| `script` | A program run under the JSON contract (below). |
| `checkpoint` | Snapshots nodes, so a later run can resume after it (see [Checkpoints and resume](#checkpoints-and-resume)). |
| `assert` | A list of assertions, each `{type: <dotted.name>, ...}`. |
| `decide` | The outcomes that can occur at this step (below). |
| `outputs` | Names mapped to JSONPath expressions starting with `$`, or to `{path: ..., from: response}` (see [Outputs](#outputs)). |
| `capture` | `screenshot: <name>`, or `screenshot: {name, full_page, target, session}` ([Screenshots](#screenshots)), and `files: [...]`. |
| `documentation` | `include: false` leaves the step out of generated guides. |

### Manual steps

A manual step pauses for a person, for what cannot be automated, such as
booting a server from an installer. Automated assertions can still
follow it.

```yaml
- id: boot-installer
  title: Boot the server from the ISO
  manual:
    instructions: Power on the server and pick the USB device.
    confirm: Did the installer reach the language screen?
    evidence:
      - { type: photo, required: false }
    timeout: 2h
    answers: { "no": install-failed }
    mutates: true
    destructive: false
  decide: [install-failed]
```

| Key | Meaning |
|---|---|
| `instructions` | Required. What to do; references are resolved, and secrets shown as `***`. |
| `confirm` | The question (default `Done?`). |
| `evidence` | Files to attach, each with a `type` (free text, such as `photo`) and `required` (default `false`). |
| `timeout` | How long to wait for an answer (default: no limit). With no answer in time, the step is blocked. |
| `answers` | Answers that reach an outcome, which the step's `decide` must list. |
| `mutates`, `destructive` | Optional; recorded in the step's result. Without them, the step counts as one that mutates. |

See [`examples/procedures/manual-check.yaml`](../examples/procedures/manual-check.yaml).

**Interactive runs.** A run is interactive when stdin and stdout are
both terminals and `--non-interactive` is not given. DART shows the
step's title and instructions, asks for each evidence file by path, then
asks the question:

```text
  Manual step boot-installer: Boot the server from the ISO

    Power on the server and pick the USB device.

  Evidence 1 of 1, photo (optional; leave blank to skip), file path: /tmp/screen.jpg
  Did the installer reach the language screen? [yes/no] yes
```

- The answers are `yes` (or `y`), `no` (or `n`), and the keys of
  `answers`, in any case. Anything else is asked again.
- A blank path skips an evidence item that is not required. A required
  item, or a path that is not a readable file, is asked again.
- Ctrl-C at the prompt cancels the run (exit `5`).
- With `--format json`, the prompts go to stderr.

**What the answer means.**

- `yes`: the run continues, if the step's own assertions pass. They read
  the confirmation (below), like any step's document.
- An answer in `answers`: that outcome is reached if its assertions pass,
  or if it has none; the step's own assertions are not evaluated. If the
  outcome's assertions fail, the run is unclassified (exit `3`): `the
  operator answered no, which maps to install-failed, but
  install-failed's assertions did not pass`.
- `no`, when `answers` does not map it: the step fails (exit `1`), with
  `the operator answered no`, through its implicit `manual.confirmed`
  check.

**Non-interactive runs.** In CI, with `--non-interactive`, or when stdin
or stdout is not a terminal, nobody can answer. The step is `blocked`:
`manual step needs a person; run interactively or supply --answers`. The
steps after it are skipped, and the run ends `incomplete` (exit `4`),
never passed. A manual step that times out is blocked in the same way.
The run is recorded as usual, with completion `completed` and status
`incomplete`.

**Agents and automation.** An agent cannot confirm a manual step unless
the run allows it: `--answers file` is refused (exit `2`) without
`--allow-agent-confirmation`. The file maps step ids to answers:

```yaml
boot-installer:
  answer: yes
  evidence: [screen.jpg]       # relative to this file, in the order of the step's evidence
  operator: release-bot        # default: --operator, else the OS user
```

The file is checked before anything runs: every entry must name a manual
step of the procedure, give an answer it accepts, and supply its required
evidence in readable files, or nothing runs (exit `2`). Its answers are
recorded with `confirmed_by: agent`. A step the file does not answer is
asked of a person in an interactive run, and is blocked otherwise.

**The confirmation.** A confirmed manual step's document is its
confirmation, which `json.*`, `output.equals` and `outputs` read:

```json
{
  "answer": "yes",
  "confirmed_by": "person",
  "operator": "ada",
  "at": "2026-12-15T04:03:49Z",
  "evidence": [
    {"type": "photo", "path": "files/boot-installer/evidence/1-screen.jpg", "sha256": "a835…"}
  ]
}
```

- `operator` is `--operator name`, or the OS user name.
- `confirmed_by` is `person`, or `agent` for an answer from `--answers`.
- Evidence files are copied into the run record under
  `files/<step id>/evidence/`, numbered in the order given. Text is
  redacted like any captured file, and a binary file gets the usual
  warning; `sha256` is of the file as supplied. The manifest lists each
  with its media type.
- The confirmation is in the step's `confirmation` in `results.json`, and
  in the `manual.confirmed` event.

### Script steps

A script step runs a program you keep beside the procedure. DART sends
it its inputs as JSON and reads back one JSON object, which the step's
assertions and outputs read like any other document.

```yaml
- id: wait-for-cluster
  title: Wait for the cluster to settle
  script:
    run: ./scripts/wait-ready.sh    # or playwright: ./topology.ts#placeGnb
    target: control-plane
    timeout: 15m
    retries: 2
    retry_delay: 5s
    idempotent: true
    mutates: false
    destructive: false
    inputs:
      expected_nodes: "{{env.node_count}}"
  outputs:
    ready_at: $.ready_at
  assert:
    - type: output.equals
      path: $.pending
      value: 0
```

| Key | Meaning |
|---|---|
| `run` | The script, relative to the procedure file's directory. It must be a file in that directory or below it: an absolute path, or one that leads out with `..` or a symbolic link, is refused. A missing script is a `dart validate` error. |
| `playwright` | A function in a JavaScript or TypeScript file, `./scripts/topology.ts#placeGnb`, that runs with a browser session's live page: see [Playwright scripts](#playwright-scripts). |
| `target` | The node a `run` script runs on (default `local`). A `playwright` script runs on the DART host, and takes no `target`. |
| `session` | The browser session a `playwright` script runs in (default `browser`). |
| `timeout` | How long each try may take (default: no limit). |
| `inputs` | A mapping, resolved like any parameter, keeping its types. |
| `retries` | How many more times to try a script that failed (default `0`). Needs `idempotent: true`. |
| `retry_delay` | The wait between tries (default `1s`). |
| `idempotent`, `mutates`, `destructive` | Required, as true or false. DART cannot infer them. |

- A script step gives exactly one of `run` or `playwright`.

[`examples/procedures/script-wait.yaml`](../examples/procedures/script-wait.yaml)
runs [`scripts/wait-ready.sh`](../examples/procedures/scripts/wait-ready.sh),
a portable `sh` script that waits for a file or a port:

```bash
(sleep 3; touch /tmp/dart-ready) &
dart run examples/procedures/script-wait.yaml
```

**The contract.** For each try, DART:

1. makes a new directory on the target that only its owner can read
   (a temporary directory on the local node, `/tmp/dart-script-<random>`
   elsewhere), and copies the script into it as `script` (mode `700`)
   and the inputs as `input.json` (mode `600`);
2. runs `./script < input.json` in that directory, with these
   environment variables:

   | Variable | Value |
   |---|---|
   | `DART_RUN_ID` | The run's id. |
   | `DART_STEP_ID` | The step's id. |
   | `DART_ARTIFACTS_DIR`, `DART_ARTIFACT_DIR` | A directory whose files are stored in the run record under `files/<step id>/`, as for `cli.exec`; set when the run keeps a record. `capture.files` works too. |

3. removes the directory, whether the script passed or not.

The script must start with a shebang line, such as `#!/bin/sh`: DART
runs it as a program. A script without one is a step error.

Its **stdout** must be exactly one JSON object, with any whitespace
around it. That object, as printed, is the step's document: `outputs`,
`output.equals`, `json.contains` and `json.not_contains` read it.
Anything else is a step error (exit `5`) quoting the output: nothing
printed, text that is not JSON, a JSON value that is not an object, or
more after the object. A non-zero exit is a step error too, quoting
stderr. The `cli.*` assertions read a command's result, so they are a
definition error on a script step, which `dart validate` reports as
`dart run` does.

Its **stderr** is for progress and diagnostics. It is stored, redacted,
in `logs/<step id>.stderr.log` and listed among the step's artifacts.

**Secret inputs.** `input.json` holds the inputs as resolved, secrets
included, so a secret is briefly in a file on the target, readable only
by the user the script runs as, until the try ends and the directory is
removed. On a node other than `local`, the files are written through
commands, so the encoded inputs are briefly on that node's command
lines too. Give a script a secret only when it needs it.

**Claiming an outcome.** On a step that decides outcomes, the script can
say which outcome happened, with a top-level `"outcome"` key:

```json
{"outcome": "degraded", "mode": "read-only"}
```

- The outcome must be one of the step's `decide:` list. Any other, or a
  claim on a step that decides nothing, is a step error (exit `5`):
  `script claimed outcome "x", which step "s" does not decide (decides:
  a, b)`.
- DART then checks the claimed outcome's assertions, and only those, not
  the step's own. If they pass, or there are none, the outcome is
  reached. If they fail, the run is unclassified (exit `3`): `script
  claimed degraded but degraded's assertions did not pass`.
- Without a claim, the step decides as any other: see
  [Outcomes](#outcomes).
- The `outcome` key stays in the document.

See `examples/procedures/script-claim.yaml`.

**Retries.** A try that exits non-zero, times out, or prints no valid
object is tried again, up to `retries` times, after `retry_delay`. An
assertion that fails, or an outcome claim, is never retried: the script
ran and said what it found. Every try is recorded, in the step's
`attempts` in `results.json`, and as a `script.attempt` event written
as the try ends. Each entry has every field:

```json
"attempts": [
  {"attempt": 1, "exit_code": 1, "duration_ms": 21, "error": "command failed with exit code 1: unknown status: broken"},
  {"attempt": 2, "exit_code": null, "duration_ms": 1003, "error": "timed out after 1s; the process group was killed"},
  {"attempt": 3, "exit_code": 0, "duration_ms": 19, "error": null}
]
```

`exit_code` is `null` for a try that did not exit, such as one that
timed out, and `error` is `null` for a try that succeeded. The stderr log separates the tries' output.
Retrying runs the script again, so only an idempotent script may be
retried: `retries` without `idempotent: true` is a validation error.

### Playwright scripts

Some browser work is easier in code than in YAML: a drag onto a canvas,
a loop over a table, a wait for something only a script can tell. A
`playwright:` script step runs a JavaScript or TypeScript function with
the live page of a [browser session](#browser-sessions), the same page
the `browser.*` steps before and after it use. As with a `run:` script,
the YAML keeps the intent and the checks, and the script reports what
it found.

```yaml
- id: create
  title: Create the deployment with a script
  script:
    playwright: ./scripts/deployments.mjs#createDeployment
    session: ui
    timeout: 30s
    idempotent: false
    mutates: true
    destructive: false
    inputs:
      name: "{{input.name}}"
  decide: [name-taken]
  outputs:
    id: $.id
```

```js
// scripts/deployments.mjs
export async function createDeployment({ page, inputs, artifactDir, log }) {
  log(`creating deployment ${inputs.name}`);
  await page.getByRole('link', { name: 'Create deployment' }).click();
  await page.getByLabel('Name').fill(inputs.name);
  await page.getByRole('button', { name: 'Create' }).click();
  if (await page.getByRole('alert').isVisible()) return { outcome: 'name-taken' };
  return { id: await page.getByTestId('deployment').last().getByRole('cell').first().innerText() };
}
```

- **The file** is relative to the procedure's directory, as a `run:`
  script's is, and must be a `.ts`, `.js`, `.mjs` or `.cjs` file. After
  `#` comes the exported function to call, named literally; without
  `#`, the module's default export is called. Whether the module has
  that function is checked when the step runs, as only Node can tell:
  `./scripts/x.mjs#place has no exported function place (its exported
  functions: a, b)`.
- **The session** is a browser session, `browser` when the step names
  none; `dart validate` refuses any other type.
- `idempotent`, `mutates` and `destructive` are required, `outputs`,
  `assert` and `decide:` work as for any script, and `target` is
  refused: the script runs on the DART host, in the browser helper.

**The contract.** DART calls the function in the run's [browser
helper](#browser), the Node process that drives the browser, with one
argument:

| Field | Value |
|---|---|
| `page` | The session's live Playwright `Page`, as the step before left it. |
| `context` | The session's Playwright `BrowserContext`. |
| `inputs` | The step's `inputs`, resolved, as a plain object. |
| `artifactDir` | A directory whose files are stored in the run record under `files/<step id>/`, as a `run:` script's `DART_ARTIFACTS_DIR`'s are; set when the run keeps a record. |
| `log` | A function: `log(...)` writes a line to the step's log, as `console.log` formats it. |

Its return value, awaited, is the step's document, exactly as a `run:`
script's stdout is: it must be one JSON object, and anything else is a
step error (exit `5`): nothing returned, a value that is not JSON, or
JSON that is not an object. A top-level `"outcome"` key is a claim of an
outcome, with [the same rules](#script-steps) as a `run:` script's.
What the function throws is a step error, with its message, redacted:
`script ./scripts/x.mjs#place threw: the map would not load`. Where a
`run:` script reads JSON on stdin and writes it on stdout, a function
takes its argument and returns its value: that is the same contract,
for a function that runs inside a process that is already running.

The step's log, `logs/<step id>.stderr.log`, redacted, has what the
script passed to `log`, what it wrote on stdout with `console.log` or
`process.stdout.write`, and the stack of what it threw. None of that
can disturb DART's own conversation with the helper, which runs on a
pipe of its own. What it writes on stderr goes to the helper's log,
`logs/browser-helper.log`, which also gets every line of the step's log
as it is written.

**What it records.** A script step's record, with the script copied into
`definitions/`, its `attempts` and its `script.attempt` events, as for a
`run:` script; its `script` names the `playwright` script and its
`session` and has no `exit_code`, and its `browser` has the page's URL
and title as the script left them.

**Imports.** The script's own imports resolve as Node resolves them,
from the script's directory up: a `node_modules` beside the procedure
works. When nothing there has them, `playwright`, `playwright-core` and
`@playwright/test` (for `expect`) resolve from where DART found
Playwright: `DART_PLAYWRIGHT_DIR`, so a script can `import { expect }
from '@playwright/test'` when that package is installed there too. That
fallback works for ES modules (`.mjs`, `.ts`, and `.js` in a package
whose `type` is `module`); a CommonJS script resolves from its own
directory alone. Use the Playwright version the helper uses, or the page
a script gets is not the kind it expects.

**Reloading.** Each step imports the script's module anew, so an edit
made while a run is paused, or between runs, applies on the next step.
The ES modules it imports in turn are loaded once a run; the CommonJS
files it requires, other than those in `node_modules`, are loaded anew
too.

**TypeScript.** Node runs a `.ts` script directly, stripping its types,
from Node 22.6; Node 22.6 to 23.5 need `--experimental-strip-types`,
which DART gives it when the run has a TypeScript script. On an older
Node, pre-flight refuses the run before anything runs:
`TypeScript playwright: scripts need Node 22.6 or later; this is Node
20.18.0; use .js/.mjs or upgrade`. Node strips types only: no `enum`,
`namespace` or parameter properties, and type imports written
`import type`. JavaScript scripts work on every Node DART's browser
steps do, Node 20 and later.

**Timeouts and Ctrl-C.** A function running in the helper cannot be
stopped on its own. When a script runs past its `timeout` (default: no
limit), or the run is canceled, DART stops the whole helper with every
browser it started, as in [Browser](#browser), and the step's error
says so: `script ./x.mjs#place timed out after 30s: the browser helper
was stopped, with its browsers, as a script's function cannot be
stopped on its own; later browser steps fail`. The run then ends as
after any step error; a browser call made after that fails with `the
browser helper was stopped after step place timed out`, and the
sessions are closed without error.

**Retries.** A function that throws, or returns no object, is tried
again, up to `retries` times, after `retry_delay`, in the same session,
on the page as it left it: only an idempotent script may be retried. A
try that timed out is not retried, as its session went with the helper.

See [`examples/procedures/browser-script.yaml`](../examples/procedures/browser-script.yaml),
which signs in with browser steps and creates a deployment in the
fixture app with
[`scripts/deployments.mjs`](../examples/procedures/scripts/deployments.mjs).

### Timeouts and killing

A `cli.exec` command or a script that runs past its `timeout`, or whose
run is canceled (Ctrl-C), is killed with every process it started. DART
starts it in a process group of its own (with `setsid`), sends the group
`SIGTERM`, and `SIGKILL` 5 seconds later if anything is still running.
The step's error says what happened: `timed out after 1s; the process
group was killed`, or why the kill failed. On a node without `setsid`,
only the command itself can be killed, and the error says so.

Running a command this way does not change its exit code, stdout or
stderr, with one exception: a command that a signal ends exits 128 plus
the signal's number, as a shell reports it. On Windows, the local node
cannot kill a command, and the error says it was not killed.

### Outcomes and decisions

```yaml
outcomes:
  success:
    default: true
  invalid-credentials:
    assert:
      - type: browser.visible
        target: { text: "Invalid username or password" }
  quota-exceeded:
    assert: [...]
    then:
      - id: no-partial-deployment
        title: Confirm nothing was left behind
        action: { type: http.request, url: "{{env.api_url}}/deployments" }

steps:
  - id: login
    title: Sign in
    action: { type: browser.click, target: { role: button, name: Sign in } }
    decide: [invalid-credentials]          # or { outcomes: [...], timeout: 45s }
    assert:
      - type: browser.url
        matches: /dashboard
```

**Outcomes:**

- Exactly one outcome is `default: true`. It is reached when the procedure
  runs to the end. It may have `assert`, as a final check, but no `then:`.
- Every other outcome ends the run.
- `unclassified`, `incomplete` and `blocked` are reserved. A run reports
  them itself.

**Decision points:**

- `decide:` names outcomes that are defined and are not the default.
- A name may appear only once in a `decide:`.
- `then:` steps cannot decide.
- An action step that decides outcomes needs assertions of its own: they
  define the happy path, which DART tells apart from the outcomes.

**Assertions on outcomes:**

- An outcome needs assertions that identify it. There are two exceptions:
  a script step that decides it, because a script can report the outcome,
  and a manual step that maps an answer to it. Every step that decides the
  outcome must be one of those two for it to go without assertions.
- Two outcomes at the same decision point cannot have identical
  assertions. Neither can an outcome and the step's own assertions,
  because both would match at once. The comparison ignores key order and
  quoting.

## References

String values can refer to other values with `{{namespace.name}}`. Spaces
inside the braces are allowed.

| Namespace | Meaning | Checked by `dart validate` |
|---|---|---|
| `input.<name>` | A procedure input. | The input must be declared. |
| `env.<name>` | A value of the [environment](#environments): its `values`, or `--env-value`. | No |
| `env.nodes.<node>.<fact>` | A fact about one of the environment's nodes, such as its address: see [Node facts](#node-facts). Read when the step runs. | The form; pre-flight checks the node exists. |
| `secret.<name>` | A secret: the `--secrets` file, or `DART_SECRET_<NAME>`. | No |
| `os.<name>` | A variable of DART's process environment. | No |
| `steps.<id>.outputs.<name>` | An earlier step's output. | The step must run earlier and declare the output. |

"Earlier" means different things in different places:

- **A main step** can use the outputs of the main steps before it.
- **An outcome's assertions and `then:` steps** can use the outputs of the
  main steps up to and including the earliest step whose `decide:` lists
  that outcome. Later main steps have not run when the outcome is reached.
  An outcome no step decides can use any main step's outputs.
- **A `then:` step** can also use the outputs of the `then:` steps before
  it in the same outcome.

Any other namespace is an error.

At run time, `input`, `env`, `secret` and `os` references are resolved
before the first step, and `steps` references when their step runs. A
value that is exactly one reference, such as `"{{input.times}}"`, keeps
its type: an integer input stays an integer. A reference inside other
text is replaced by its text; a mapping or list becomes JSON. An `os`
variable that is set but empty is the empty string; one that is not set
is an error.

### Literal `{{`

Every `{{` starts a reference that runs to the next `}}`, and a `{{` with
no `}}` after it is an error. To write a literal `{{`, such as in a Docker
or other Go template, use `\{{`:

```yaml
command: docker inspect -f '\{{.State.Running}}' web    # plain or single-quoted: \{{
command: "docker ps --format \\{{.Names}}"               # double-quoted YAML: \\{{
```

The three characters `\{{` are always the escape; backslashes themselves are
not escaped, so `\\{{x}}` is a literal `\` followed by a literal `{{x}}`. A
`}}` on its own is plain text.

In this format, `env.*` means the environment definition. In legacy suites
it means the process environment, so procedures use `os.*` for that.

## Actions and assertions

These are the types this build provides. `dart validate` checks their
parameters; it warns about a type it does not know, and `dart run`
refuses to run a procedure that uses one. The browser actions and
assertions are under [Browser](#browser).

### `cli.exec`

Runs a shell command (`/bin/sh`) on a node.

| Parameter | Meaning |
|---|---|
| `command` | Required. The command. |
| `target` | The node (default `local`): one of the [environment's](#environments) nodes, or `local`. |
| `env` | A mapping of environment variables for the command. |
| `workdir` | The directory to run in. |
| `timeout` | How long to wait, such as `30s` (default: no limit). A command that times out is an error, and is killed with every process it started: see [Timeouts](#timeouts-and-killing). |

It records the exit code, stdout, stderr and duration. If stdout is JSON,
it is the step's document, which outputs and the `json.*` and
`output.equals` assertions read. A step with no `cli.exit_code` or
`cli.exit_code_not` assertion gets an implicit `cli.exit_code` of `0`,
shown as `(implicit)`.

### `http.request`

Sends an HTTP request from the machine DART runs on.

| Parameter | Meaning |
|---|---|
| `url` | Required. The URL. In a [session](#sessions) with a `base_url`, it can be relative to it. |
| `session` | The [session](#sessions) to send the request in, which keeps cookies from one step to the next. Without one, the request has a client of its own, with no cookies, as it always has. |
| `method` | `GET` (default), `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE` or `OPTIONS`. |
| `headers` | A mapping of request headers. |
| `body` | A string, sent as it is; or a mapping or list, sent as JSON with `Content-Type: application/json`. |
| `form` | A mapping of form fields, URL-encoded and sent with `Content-Type: application/x-www-form-urlencoded`, as a browser submits a form. Give `body` or `form`, not both. |
| `query` | A mapping of query parameters, URL-encoded and added to the URL's own query; one given here replaces one of the same name in the URL. |
| `follow_redirects` | Follow redirects (default `true`). With `false`, the step observes the redirect response itself, such as a `303` and its `Location`. |
| `timeout` | How long to wait for the response (default `30s`, or the session's). |
| `insecure_tls` | Accept any TLS certificate (default `false`, or the session's). |

It records the status, headers, body and duration, and the session it
was sent in, and writes the whole exchange to [`api/`](#api). Credential
headers are masked in the record (see [Secrets](#secrets)). In a
session, the recorded response headers leave out `Set-Cookie`, and
`cookies_set` names the cookies the response set instead; an output's
`from: response` does not see it either. Assertions still judge it, as
the response had it: `http.header` with `name: Set-Cookie`, or a `json.*`
assertion with `from: response`, can check the sign-in set its cookie,
with `follow_redirects: false` to see the response that set it. If the body is JSON,
it is the step's document. Any status is a response: a step that cares
about the status asserts `http.status`. A request that cannot be sent,
such as one that cannot connect, is an error.

### Assertions

| Type | Parameters | Passes when |
|---|---|---|
| `cli.<check>` | `value` | The legacy `evaluate` check of the same name passes: `exit_code`, `exit_code_not`, `contains`, `not_contains`, `match`, `regex`, `empty`, `line_count`, `gt`, `lt`, `ge`, `le`, `max_duration`, `json_path`, and the `stderr_*` forms. Only on a `cli.exec` step. |
| `http.status` | `value`: a status or a list | The status is the value, or one of the list. Only on an `http.request` step. |
| `http.header` | `name`, and one of `equals`, `contains`, `matches` (RE2) or `exists: true\|false` | The response header `name`, in any case, has the value, contains the text or matches the pattern; or exists, or not. A missing header fails all but `exists: false`. Only on an `http.request` step. |
| `http.duration` | `max`: a duration | The request, from sending it to reading the whole response, took at most `max`. Only on an `http.request` step. |
| `json.contains` | `path`, `value` | Some match of the JSONPath `path` in the document equals `value`. |
| `json.not_contains` | `path`, `value` | No match of `path` equals `value`. |
| `output.equals` | `path`, `value` | `path` matches exactly one value, and it equals `value`. |
| `json.equals` | `path`, `value`, `from` | What `path` matches is deeply equal to `value` (below). |
| `json.count` | `path`, and `equals`, or `min` and/or `max` (one at least, which `dart validate` checks); `from` | `path` matches that many values. |
| `json.matches` | `path`, `pattern` (RE2), `from` | `path` matches at least one value, and every match is a string the pattern matches. The pattern matches anywhere unless anchored with `^` and `$`. |
| `json.exists` | `path`, `value: true\|false` (default `true`), `from` | `path` matches at least one value, or, with `value: false`, none. A `null` is a match. |
| `json.type` | `path`, `is`, `from` | `path` matches at least one value, and every match is of the JSON type `is`: `string`, `number`, `boolean`, `object`, `array` or `null`; `is: null` may be written unquoted. The parameter is `is`, as `type` names the assertion. |

The `cli.*` checks behave exactly as in legacy suites. For example, in
`cli.regex` a `$` does not match before the newline that ends stdout
unless the pattern turns on multi-line mode: use `(?m)^ready$`, not
`^ready$`, for a command that prints `ready`.

Numbers compare by value, so `2` equals `2.0`. The `json.*` and
`output.equals` assertions fail when the response or stdout is not JSON.

**`json.equals` and `json.contains`.** `json.contains` asks whether any
one match equals the value, and compares loosely, by text: `"2"` equals
`2`. `json.equals` compares the whole of what the path matches, deeply
and by type: objects key by key, arrays in order, `"2"` not equal to `2`
(numbers still compare by value). A singular path, one of names and
indexes only such as `$.items[0].name`, compares the one value it
matches; any other path, such as `$.items[*].name`, compares the list of
all its matches, in document order:

```yaml
- { type: json.contains, path: "$.items[*].name", value: campus-1 }   # campus-1 is among them
- { type: json.equals, path: "$.items[*].name", value: [campus-1, campus-2] }   # exactly these, in order
- { type: json.equals, path: $.items[0], value: { id: 1, name: campus-1 } }    # this whole object
```

**`from: response`.** The newer `json.*` assertions (`json.equals`,
`json.count`, `json.matches`, `json.exists` and `json.type`) take
`from: response` to read an `http.request` step's whole response,
`{"status": ..., "headers": {...}, "body": ...}`, as [outputs](#outputs)
do, with credential headers masked; `dart validate` reports it on any
other step. Each assertion is a pure function of the step's result, so
it gives the same answer in a step's `assert:`, in an outcome, in a
`then:` step and when a decision point weighs it again.
Paths are [RFC 9535](https://www.rfc-editor.org/rfc/rfc9535) JSONPath,
such as `$.items[*].name`.

[`examples/procedures/http-assertions.yaml`](../examples/procedures/http-assertions.yaml)
uses these assertions against the fixture app, in steps, in an outcome
and in its `then:` step.

### Outputs

```yaml
outputs:
  token: $.access_token
```

Each output is a JSONPath into the step's document and must match exactly
one value. No document, no match, or more than one match is an error that
names the output. Later steps use it as
`{{steps.<step id>.outputs.<name>}}`.

An `http.request` step's document is its response body. To read the
status or a header too, give the output as `{path: ..., from: response}`:
the path then reads the whole response as one document,
`{"status": 200, "headers": {...}, "body": ...}`. Headers are keyed by
their canonical names, such as `Content-Type` and `Location`, with the
first value of each; `body` is the decoded JSON body, or the body as text
when it is not JSON. Paths without `from:` read the body, as they always
have.

```yaml
outputs:
  id: $.id                                     # the JSON body
  status: { path: $.status, from: response }
  location: { path: "$.headers['Location']", from: response }
```

`from: response` is only for an `http.request` step; `dart validate`
reports it on any other.

## Sessions

A session is something that steps share for the length of a run. This
build has three types. `http` is an HTTP client whose cookie jar lasts
from one step to the next, so a step can sign in and the steps after it
call the application as the signed-in user. `browser` is a browser page,
which the [browser steps](#browser) work through. `console` is the text
console of an environment's virtual machine, which the [console
steps](#console) type on and read. A procedure declares its
sessions by name, and a step names the one it runs in with `session:`.

```yaml
sessions:
  app:
    type: http
    base_url: "{{env.app_url}}"
    headers: { X-Team: qa }

steps:
  - id: sign-in
    title: Sign in through the login form
    action:
      type: http.request
      session: app
      method: POST
      url: /login
      form: { username: admin, password: "{{secret.admin_password}}" }
    assert: [{ type: http.status, value: 200 }]

  - id: whoami
    title: Ask the API who is signed in
    action: { type: http.request, session: app, url: /api/whoami }
    assert: [{ type: json.contains, path: $.user, value: admin }]
```

[`examples/procedures/http-session.yaml`](../examples/procedures/http-session.yaml)
runs this against the fixture app.

An `http` session takes:

| Parameter | Meaning |
|---|---|
| `type` | Required: `http`. |
| `base_url` | An absolute `http` or `https` URL that a step's relative `url` resolves against. |
| `headers` | Headers every request in the session sends. A step's own headers override them, whatever their case. |
| `cookies` | Keep the cookies responses set, and send them back (default `true`). |
| `insecure_tls` | Accept any TLS certificate (default `false`). A step's own `insecure_tls` overrides it. |
| `timeout` | How long each request waits for its response (default `30s`). A step's own `timeout` overrides it. |

Relative URLs resolve as a browser resolves a link (RFC 3986): with
`base_url: http://h/api/`, `url: items` goes to `http://h/api/items` and
`url: /items` to `http://h/items`. Without the trailing `/`, `items`
replaces the last segment, `api`. An absolute `url` ignores the base. A
relative `url` in a session without a `base_url` is an error when the step
runs. A step with no `session:` is unchanged: its `url` is used as it is.

The session's parameters can use `input`, `env`, `secret` and `os`
references. Pre-flight checks that they resolve, for every session a
step uses, so a missing secret refuses the run (exit `2`) before any
step runs; their values are applied when the session opens, and a
`base_url` that resolves to a relative URL is an error then. They cannot
use step outputs, as a session is declared before any step runs. A secret in a header is
redacted like any other. A cookie's value is never written to the record
(see [Secrets](#secrets)); a cookie the application echoes in a
response body is not redacted.

**The default session.** Every procedure has a session called `http`
without declaring it: an `http` session with the defaults above, no
`base_url` and cookies on. Declare `http` to configure it; it must then
be of type `http`.

**Lifetime.** A run opens a session the first time a step uses it, so a
session no step reaches is never opened, and closes every session it
opened after its last step, before the environment is cleaned up, however
the run ends: passed, failed, on an error, at an outcome or on Ctrl-C.
The record says which sessions were used: the
[`session.opened` and `session.closed`](#eventsjsonl) events, and
`sessions` in [`results.json`](#resultsjson) and
[`manifest.json`](#manifestjson). A session that fails to open fails the
step that needed it.

**Scope.** `dart run` gives the run one set of sessions, shared by its
main steps and an outcome's `then:` steps. `dart test` gives each case a
set of its own, so a case never inherits another's cookies, and cases
stay independent, whatever order they run in.

`dart validate` checks that every `session:` names a declared session or
a default one, `http` or `browser`, that it is the type the action or
assertion needs, that the type exists, and its parameters. A `session:`
cannot be a reference. A declared session no step uses is a warning. The
names `http` and `browser` belong to the default sessions: a session
declared with one of them must be of that type.

## Browser

Browser steps work through a web application's pages as a person would:
they open pages, fill in forms, click, and check what the page shows.
DART drives the browser with [Playwright](https://playwright.dev), through
a small helper program it carries and runs with Node.

```yaml
sessions:
  ui:
    type: browser
    base_url: "{{env.app_url}}"

steps:
  - id: open
    title: Open the sign-in page
    action: { type: browser.goto, session: ui, url: /login }
    assert: [{ type: browser.title, contains: Sign in }]

  - id: password
    title: Enter the password
    action:
      type: browser.fill
      session: ui
      target: { label: Password }
      value: "{{secret.admin_password}}"

  - id: sign-in
    title: Sign in
    action:
      type: browser.click
      session: ui
      target: { role: button, name: Sign in }
    assert:
      - type: browser.url
        matches: /deployments$
      - type: browser.visible
        target: { role: heading, name: Deployments }
```

[`examples/procedures/browser-signin.yaml`](../examples/procedures/browser-signin.yaml)
signs in to the fixture app, creates a deployment through its form and
checks the list shows it.

### Setup

Browser steps need, on the machine DART runs on:

- **Node 20 or later**: `node` on the `PATH`, or the one `DART_NODE`
  names.
- **Playwright 1.65 or later**, with the browsers it runs. DART is tested
  with Playwright 1.65.x; a newer one is used, with a note in the
  helper's log, and an older one is refused, naming the minimum.

Playwright is not part of DART. `dart browser install` installs it, and
its browsers, in a directory DART looks in by itself:

```sh
dart browser install                   # Playwright 1.65.2 and Chromium
dart browser check                     # what a browser step would use
```

A project that already has Playwright needs nothing: DART finds it as
Node would. Or install it in a directory of your own and point
`DART_PLAYWRIGHT_DIR` at it:

```sh
mkdir -p ~/dart-playwright && cd ~/dart-playwright
npm init -y && npm i playwright@1.65.2
npx playwright install chromium        # and firefox, webkit if you use them
export DART_PLAYWRIGHT_DIR=~/dart-playwright
```

DART looks for Playwright (the `playwright` package, or
`playwright-core`) in `node_modules`, in this order, and uses the first
it finds:

1. `DART_PLAYWRIGHT_DIR`.
2. `DART_BROWSER_DIR`: a directory `dart browser install --dir` made.
3. The default directory `dart browser install` installs in:
   `dart/browser` in the user's cache directory, which is
   `$XDG_CACHE_HOME/dart/browser`, or `~/.cache/dart/browser`, on Linux;
   `~/Library/Caches/dart/browser` on macOS; and
   `%LocalAppData%\dart\browser` on Windows. It is looked in only when it
   exists.
4. As Node would, from the procedure's directory and from the working
   directory.

Without `DART_BROWSER_DIR` or the default directory, the order is what it
always was. When the directory it uses is one `dart browser install`
made (it has a `dart-browser.json`), the browsers come from its
`browsers` directory, and Node from its `node` directory when it has
one, unless `DART_NODE` names another. Without Playwright, a run with a
browser step is refused in pre-flight, before its first step, with exit
`5`: `browser steps need Node and Playwright: install with npm i
playwright and npx playwright install chromium, or set
DART_PLAYWRIGHT_DIR`. A Node or Playwright too old is refused the same
way.

**Nothing else needs Node.** `dart validate` checks browser steps without
it, and a run with no browser step never starts it. A run with one, a
browser session or a `playwright:` script, starts one helper in
pre-flight, which checks Node and finds Playwright and its version; in
`dart test`, each such case's pre-flight does. The helper holds all the
run's browser sessions, launching a browser when a session opens, and
stops it when the run ends, with every browser it started:
on Ctrl-C and timeouts too, as it stops [scripts](#timeouts-and-killing),
with `SIGTERM`, then `SIGKILL`. Without the internet, copy a [browser
directory](#air-gapped-sites) in, or [run the browsers
elsewhere](#a-browser-server-elsewhere) and `connect` to them.

[Playwright scripts](#playwright-scripts) in TypeScript need Node 22.6
or later; JavaScript ones, and every other browser step, need Node 20.

### `dart browser install` and `dart browser check`

```text
dart browser install [--dir D] [--engine chromium,firefox,webkit] [--playwright V] [--node V]
dart browser check [--json]
```

`dart browser install` makes a browser directory:

| Flag | Meaning |
|---|---|
| `--dir D` | Where. Default: the default directory above, which DART looks in by itself. Another needs `DART_BROWSER_DIR` set to it. |
| `--engine E` | The engines: comma-separated, or the flag repeated. Default `chromium`. |
| `--playwright V` | The Playwright version, exactly: `1.65.0` or later. Default `1.65.2`, the one DART is tested with. |
| `--node V` | Download Node too: `22.12.0`, or `22` for the latest 22.x. Without it, the host's `node` and `npm` install, and the host's `node` runs the helper. |

It installs `playwright@V` with npm into `D/node_modules`, then the
engines' browsers with Playwright's own installer into `D/browsers`,
and writes `D/dart-browser.json`: the Playwright version, the engines,
the Node version when it brought Node, DART's version and when. It
needs the network while it installs: the npm registry (or the mirror npm
is configured for), Playwright's browser downloads (or
`PLAYWRIGHT_DOWNLOAD_HOST`), and for `--node`, nodejs.org.

`--node` downloads the official build for this operating system and
architecture from `https://nodejs.org/dist`, and checks its SHA-256
against that release's `SHASUMS256.txt`, refusing it when they differ.
That is HTTPS and a checksum, both from nodejs.org: the signature on
`SHASUMS256.txt` is not checked. Where that matters, verify Node
yourself and run without `--node`.

Run again with the same versions, it changes nothing, and says `up to
date`; another engine installs that engine alone; another Playwright
version replaces Playwright and its browsers; another `--node` version
replaces the directory's Node. What is new is installed into a staging
directory beside `D`, `.<name of D>-staging-*`, and moved into `D` only
once all of it has succeeded, `dart-browser.json` last: when an install
fails or is interrupted (Ctrl-C), `D` is as it was, and the staging
directory is removed. It exits `0` when done, `2` for a flag it refuses,
such as a Playwright older than `1.65.0`, before it downloads anything,
and `5` when it can't install: no `npm` or `node` (give `--node` to
bring them), or a download that failed.

`dart browser check` says what a browser step run from here would use,
looking where `dart run` does: Node, its version and where it came from
(`DART_NODE`, the browser directory, or `PATH`), Playwright, its
version, directory and which of the places above it came from, and each
engine's browser, installed or missing:

```text
node:        /opt/dart-browser/node/bin/node 22.12.0 (from bundle)
playwright:  playwright 1.65.2 in /opt/dart-browser/node_modules/playwright (from env, DART_BROWSER_DIR)
bundle:      /opt/dart-browser
browsers:    /opt/dart-browser/browsers
  chromium   installed  /opt/dart-browser/browsers/chromium-1255/chrome-linux64/chrome
  firefox    missing
  webkit     missing
browser steps can run
```

It exits `0` when browser steps can run, with at least one engine
installed, and `5` when they can't, with what to do. `--json` prints
the same as JSON: `usable`, `node`, `playwright` (with `source`: `env`,
`managed` or `node-resolution`, and `env_var`), `bundle`,
`browsers_path`, `engines`, `error` and `hints`. It doesn't check that a
session's `connect` server is reachable.

### Air-gapped sites

Air-gapped means no internet, not no network. Either copy a browser
directory in, or [run the browsers elsewhere](#a-browser-server-elsewhere).

To copy one in, install it on a machine with the internet and **the
same operating system and architecture** as the machine DART runs on
(Linux x64 for Linux x64: browsers and Node are native code), with Node
in it:

```sh
dart browser install --dir ./dart-browser --node 22 --engine chromium
tar czf dart-browser.tar.gz dart-browser
```

Copy `dart-browser.tar.gz` across, then:

```sh
tar xzf dart-browser.tar.gz -C /opt
export DART_BROWSER_DIR=/opt/dart-browser
dart browser check
```

What doesn't travel in it: the system libraries the browsers need. On
Linux, those are the distribution's packages, which `npx playwright
install-deps chromium` installs, with the distribution's package
manager, from its mirror: install them on the target from your local
package mirror, as for any package. `dart browser check` finds a
browser that is present, not one that can start: run a procedure, or
the example, to see it start.

### A browser server elsewhere

A session with `connect` runs its browser on a Playwright browser
server, and launches nothing here. Start one on a host that has the
browsers, with the same Playwright version as DART's helper uses:

```sh
npx playwright run-server --port 3000 --host 0.0.0.0
```

or `launchServer` from a script of your own. Then, in the procedure:

```yaml
sessions:
  ui:
    type: browser
    connect: ws://browsers.lab:3000/
```

With `connect`, the machine DART runs on still needs Node and the
Playwright package, as above, but no browsers. The client and the server
must run the same Playwright version: when they don't, the session
fails to open, saying so, `the browser server at ws://browsers.lab:3000/
runs Playwright 1.64, but DART's browser helper uses Playwright 1.65`.
`dart browser check` says which version DART uses.

**The browser server has no authentication.** Anyone who can reach its
port can drive browsers on that host, and through them, what that host
can reach. Bind it to a trusted network only (`--host` names the
address it listens on: `127.0.0.1` for this machine alone), or put it
behind something that authenticates, as `wss://`.

### Browser sessions

A browser session is a page, in a browser context of its own: its own
cookies and storage, from first step to last. Every procedure has a
default browser session called `browser`, which a browser step or
assertion uses when it names none; declare one, by that name or another,
to set its parameters. Two sessions are two independent pages, signed in
as different users if need be.

| Parameter | Meaning |
|---|---|
| `engine` | `chromium` (default), `firefox` or `webkit`. |
| `headless` | Run without a window (default `true`). `false` shows the browser, to watch a run. |
| `base_url` | An absolute `http` or `https` URL that `browser.goto`'s relative URLs resolve against, as [an `http` session's](#sessions) do. |
| `viewport` | The page's size: `{ width: 1280, height: 720 }`. |
| `locale` | The browser's locale, such as `en-GB`. |
| `timezone` | The browser's time zone, such as `Europe/London`. |
| `connect` | A Playwright browser server's `ws://` or `wss://` endpoint: the session's browser runs there, and nothing is launched here. Start one with `npx playwright run-server`, of the same Playwright version. |
| `device_scale_factor` | Device pixels per CSS pixel, above 0 and at most 4 (default `1`): `2` takes screenshots as a high-density screen shows the page. |
| `color_scheme` | `light` or `dark`: the color scheme the page sees, as `prefers-color-scheme`. |
| `reduced_motion` | `true` asks the page to reduce its motion, as `prefers-reduced-motion` does (default `false`). |
| `diagnostics` | When a step that used the session leaves [its page](#diagnostics): `on_failure` (default), `always` or `never`. |
| `trace` | Record a [Playwright trace](#browser-logs-and-traces) of the session, kept `on_failure`, `always`, or `never` (default). |

Parameters can use references, checked in pre-flight and applied when
the session opens, as for `http` sessions. A session opens when a step
first uses it, and closes when the run ends.

### Targets

A browser step finds the element it acts on, and an assertion the one it
looks at, by a `target`: exactly one locator.

| Locator | Finds |
|---|---|
| `role`, with `name` | An element by its accessible role and name: `{ role: button, name: Save }`, `{ role: link, name: Deploy }`, `{ role: heading, name: Deployments }`. The best choice: it is what a person, or a screen reader, sees. |
| `label` | A form field by its label: `{ label: Password }`. |
| `text` | An element by its text: `{ text: Deployment created }`. |
| `placeholder` | A field by its placeholder: `{ placeholder: Search }`. |
| `testid` | An element by its `data-testid` attribute: `{ testid: user }`. |
| `css` | A CSS selector, the escape hatch: `{ css: "tr[data-testid=deployment] td:first-child" }`. |

`name`, `label`, `text` and `placeholder` match case-insensitively, as a
substring; `exact: true` makes them match the whole text, case and all.
Values can use references: `{ role: cell, name: "{{input.name}}", exact:
true }`. An action acts on exactly one element: a target that matches
several is an error that says so.

Actions wait for their target, as Playwright does: until it is attached,
visible, stable and enabled, up to the step's `timeout` (default `30s`).
There are no fixed sleeps.

### Actions

Every browser action takes `session` (default `browser`) and `timeout`
(default `30s`). Its result records the page's URL and title after the
action, and how long it took.

| Action | Parameters | Does |
|---|---|---|
| `browser.goto` | `url` | Opens the URL; a relative one resolves against the session's `base_url`, and without one is an error. Waits for the page to load. |
| `browser.click` | `target` | Clicks the target, and waits for any page it opens to load. |
| `browser.fill` | `target`, `value` | Fills the target, an input or text area, with `value`, replacing what was there. |
| `browser.select` | `target`, and `value` or `values` | Selects an option of the target, a `select`, by value or label; `values`, a list, selects several. |
| `browser.press` | `key`, `target` | Presses a key, as Playwright names it (`Enter`, `Tab`, `Control+A`), in the target or, without one, the page. |
| `browser.check` | `target` | Checks a checkbox or radio button. |
| `browser.uncheck` | `target` | Unchecks a checkbox. |
| `browser.read` | `target`, and `property` or `attribute` | Reads the target's visible text (`property: text`, the default), its value (`property: value`), or an attribute (`attribute: href`; `null` when it has none) into the document `{"value": ...}`, for `outputs` and `json.*` assertions. |

```yaml
- id: read-id
  title: Read the new deployment's ID
  action:
    type: browser.read
    target: { css: "tr:has(td:text-is('{{input.name}}')) td:first-child" }
  outputs:
    id: $.value
```

### Browser assertions

Browser assertions look at the page as it is now, not at what the action
returned, so they can go on any step: after an `http.request`, a
`cli.exec` or a script, to check what the application shows. They look
at the page of the session they name with `session:`, else the step's
own browser session, else `browser`. A session no step has used has no
page yet, and the assertion is an error: it never opens a browser.

| Assertion | Parameters | Passes when |
|---|---|---|
| `browser.visible` | `target` | Exactly one element matches the target, and it is visible. |
| `browser.hidden` | `target` | No element matches the target, or the one that does is hidden. |
| `browser.text` | `target`, one of `equals`, `contains`, `matches` | The target's visible text equals (leading and trailing space aside), contains, or matches the regular expression (RE2). |
| `browser.value` | `target`, `equals` | The target's value, a field's, is `equals`. |
| `browser.url` | one of `equals`, `contains`, `matches` | The page's URL does. |
| `browser.title` | one of `equals`, `contains`, `matches` | The page's title does. |

They are **live**: a page changes after an action, as it loads, renders
or answers, so each looks again and again, every 100ms, until it passes
or its `timeout` (default `5s`) ends, and then fails with what it last
saw. That holds in a step's `assert:`, in a `then:` step and in the
default outcome's final check. The assertions of a step run one after
another, so a failing step takes up to its action's time plus `5s` for
each browser assertion that fails, `15s` for three.

At a [decision point](#outcomes-and-decisions) the decision does the
waiting: every round looks at each browser assertion once, and the
decision polls, every 500ms, until one set passes or its own `timeout`
ends. An assertion's own `timeout` does not apply there, and `dart
validate` warns of one.

```yaml
outcomes:
  created: { default: true }
  name-taken:
    assert: [{ type: browser.visible, target: { role: alert } }]
steps:
  - id: create
    title: Create the deployment
    action: { type: browser.click, target: { role: button, name: Create } }
    decide: { outcomes: [name-taken], timeout: 10s }
    assert: [{ type: browser.url, matches: /deployments$ }]
```

### Screenshots

A step takes a screenshot of a browser page with `capture.screenshot`:

```yaml
- id: sign-in
  title: Sign in
  action: { type: browser.click, target: { role: button, name: Sign in } }
  assert: [{ type: browser.url, matches: /deployments$ }]
  capture: { screenshot: deployments }

- id: create
  title: Create the deployment
  action: { type: browser.click, target: { role: button, name: Create } }
  capture:
    screenshot:
      name: created
      target: { role: table }     # the element alone
```

The short form is a name; the long form is a mapping with `name` and:

| Key | Meaning |
|---|---|
| `full_page` | The whole scrollable page, not only the viewport (default `false`). |
| `target` | Only this element: a [target](#targets). Not with `full_page`. |
| `session` | The browser session to take: by default the step's own, else `browser`, as for [assertions](#browser-assertions). |

A console step's screenshot is of its [console session](#console)'s
whole display, which `session:` can name too. `full_page` and `target`
are for browser pages: on a console session, `dart validate` reports
them.

**A console screenshot is not redacted.** It is a picture of the
display, and DART cannot mask pixels: a guest that echoes a secret, or
prints one, shows it in the screenshot as on the screen. Screen text is
redacted; a screenshot is not. Don't capture a screenshot of a console
step whose screen may show a secret.

It is saved as `screenshots/<step id>-<name>.png`. A name is lowercase
letters, digits, `.`, `_` and `-`, unique in the procedure, and not
`failure` or `page`, which [diagnostics](#diagnostics) use; `dart
validate` checks that no two screenshots would share a file.

The screenshot is taken when the step has ended: after its action, its
assertions or decision, and its outputs, so it shows the page the step
was judged on, **whether the step passed or failed**. A screenshot of a
failed step is often the one that matters, and taking it before the
assertions would show the page before it had settled. A step can take a
screenshot of a page whatever its action: an `http.request` step can
take the browser's page after changing what it shows. A session no step
has used has no page, and is not opened for a screenshot. Without
`session`, the screenshot is of the step's own browser session, the one
its browser action or `playwright:` script names, or the default one;
when that session failed to open, the step has failed, and the
screenshot is a warning on it (`session ui has no page: it failed to
open`): no other session's page stands in for it.

A screenshot that cannot be taken makes a step that passed an error:
evidence asked for must not go missing unseen. On a step that had failed
already, it is a `step.warning`. Each screenshot is listed in the step's
`evidence` in `results.json`, among its `artifacts` in the events, and
in the manifest, with kind `screenshot`.

### Repeatable screenshots

The same page can look different from one run to the next: another
window size, screen density, font smoothing, theme, an animation caught
halfway, the time of day. For screenshots that change only when the
application does, give the session what decides how it draws:

```yaml
sessions:
  ui:
    type: browser
    viewport: { width: 1280, height: 800 }
    device_scale_factor: 1
    color_scheme: light
    reduced_motion: true
    locale: en-US
    timezone: UTC
```

DART also stops CSS animations and hides the text cursor while it takes
a screenshot. The browser engine, and its version, which the manifest
records, and the fonts installed on the machine still matter: run
documentation from one place, such as CI. DART does not compare
screenshots between runs, and keeps none from an earlier run: every run
takes its own.

### Diagnostics

When a step that used a browser session fails, errors or is
unclassified, DART keeps the page as the step left it, with nothing to
ask for:

- `screenshots/<step id>-failure.png`: the viewport;
- `browser/<step id>-dom.html`: the page's HTML as the browser had it,
  redacted;
- the page's URL and title, in the step's `evidence` in `results.json`.

A step used a session when its action ran in it, or an assertion or
screenshot looked at it. A step that used several keeps the page of the
first as above, and of the others as `<step id>-<session>-failure.png`
and `<step id>-<session>-dom.html`.

The session's `diagnostics` says when: `on_failure` (the default),
`always`, which keeps every step's page, as `<step id>-page.png`, or
`never`. It is a setting of the session, beside `trace`, as both say
what to keep of one browser, and a procedure with two can keep more of
one; the default `browser` session takes it when declared. Diagnostics
that cannot be taken are a `step.warning`; they never change how the
step ended. They are bounded by 15 seconds.

### Browser logs and traces

The run keeps what its pages did, from every browser session, as JSON
lines with each entry's `session` and `step`:

- `browser/console.jsonl`: each console message, with `time`, `level`
  (`log`, `warning`, `error`, ...) and `text`, and each uncaught error
  in a page, with `level` `error` and `source` `pageerror`.
- `browser/network.jsonl`: each request, with `time`, `method`, `url`,
  `status`, `resource_type`, `duration_ms`, and `failure` for one that
  failed. No headers, no bodies.

Both are redacted. Each holds up to 4 MiB, and a session keeps up to
5,000 entries of each between two steps; what is cut is counted in the
file.

A session with `trace: on_failure` or `always` records a [Playwright
trace](https://playwright.dev/docs/trace-viewer): every action, a
snapshot of the page before and after it, the console and the network.
It is kept as `browser/<session>-trace.zip`, with `on_failure` only when
a step that used the session failed, errored or was unclassified.
Open it with `npx playwright show-trace browser/ui-trace.zip`.

### What browser evidence may contain

A screenshot shows whatever was on the screen, and DART cannot redact a
picture: a name, an email address, a token on a settings page. DART
**covers every field a step filled from a secret** in its screenshots,
of that session, from then on, with Playwright's mask (a solid box), and
a password field shows dots anyway. But a secret the application shows
elsewhere, after it was typed, or one it was never given as a secret, is
in the picture.

When a step fills a secret into a field that is not a password field,
which shows what is typed, the run warns, with a `step.warning` and on
stderr, and still takes the step's screenshots, with the field covered.

A **trace holds everything**: each action's values, secrets typed in
included, the page's HTML and every request and response, headers and
bodies. DART cannot redact it, and marks it `unredacted` in the
manifest, as it does screenshots. Keep traces for debugging, not in
records you share, and prefer fixture data, not real credentials, in
runs whose evidence is published. The DOM snapshots and logs are
redacted, as text: a secret DART knows is replaced, other personal data
is not.

### What is recorded

- Each browser action's result: the session, the page's URL and title
  after it, and its duration; for `browser.read`, the document.
- Each assertion's expected and actual: `role button "Save" visible`,
  `hidden`; `URL matching /deployments$`, the URL it saw.
- `sessions` in `results.json` and `manifest.json`, and the
  `session.opened` and `session.closed` events.
- `drivers` in `manifest.json`: Playwright's version and package, the
  Node it ran on, the helper's protocol and digest, and each browser
  engine and version the run's sessions used, and `source`: where DART
  found Playwright, `env` (`DART_PLAYWRIGHT_DIR` or `DART_BROWSER_DIR`),
  `managed` (the default browser directory) or `node-resolution`.
- `logs/browser-helper.log`: the helper's log, redacted. It names each
  operation and how long it took, never the values sent: what a step
  fills in is not logged.
- `screenshots/`: each step's [screenshot](#screenshots), and the
  [diagnostics](#diagnostics) of a step that failed; `browser/`: their
  DOM snapshots, the run's [console and network logs](#browser-logs-and-traces),
  and traces.

A value filled in from a secret is never in the record's text: not in
the results, the logs or the DOM snapshots, and an error that echoes a
target or value is redacted like any other. Pictures and traces are
another matter: see [What browser evidence may
contain](#what-browser-evidence-may-contain).

## Console

Console steps work at a virtual machine's text console as a person at
its keyboard would: they press keys, type, and wait for the screen to
show something, such as a login prompt or an installer's question. They
reach machines nothing else can, before the network is up, in a rescue
shell or in an installer.

```yaml
sessions:
  vm:
    type: console
    node: vm

steps:
  - id: login-prompt
    title: Wait for the login prompt
    action: { type: console.press, session: vm, keys: ret }
    assert:
      - { type: console.text, contains: "login:", timeout: 3m }

  - id: user
    title: Type the user name
    action: { type: console.type, session: vm, text: "ubuntu\n" }
    assert: [{ type: console.text, contains: "Password:" }]

  - id: password
    title: Type the password
    action: { type: console.type, session: vm, text: "{{secret.console_password}}\n" }
    assert:
      - { type: console.text, matches: "(?m)^ubuntu@[^:]+:~\\$" }
    capture: { screenshot: signed-in }
```

[`examples/procedures/console-login.yaml`](../examples/procedures/console-login.yaml)
signs in at the console of the virtual machine in
[`examples/environments/lxd-vm.yaml`](../examples/environments/lxd-vm.yaml).

### The console session

A `console` session is one node's console. The node comes from the
run's environment (`--env`): an `lxd-vm` node, or an `lxd` node with
`instance_type: virtual-machine`, with its console turned on in its
options, as the legacy console step needs:

```yaml
nodes:
  - name: vm
    type: lxd-vm
    options:
      image: ubuntu:noble
      console:
        qmp: true
        sudo: auto      # auto, always or never
```

DART sends keys through a QMP socket it asks QEMU to open, and reads the
screen from the guest's `/dev/vcsa`, as the legacy console step does.
The socket and screenshots live in LXD's root-owned directory, so `sudo`
says how DART reaches them: `auto` uses `sudo -n` when DART is not root,
`always` uses it even as root, and `never` refuses unless DART is root.
LXD must be local. [Console access](node-types.md#console-access) in
the node types documentation lists every option and the sudoers line a
non-root run needs; the node's setup checks it before the machine is
created. Screen text is read through the LXD guest agent, which the
machine's image must run.

| Parameter | Meaning |
|---|---|
| `type` | Required: `console`. |
| `node` | Required: the environment's node whose console it is. |
| `vt` | The virtual terminal `console.text` reads, and a failed step's evidence shows: 1 to 63 (default `1`). |
| `key_delay` | The pause between keys (default none, at most `5s`). |
| `hold` | How long each key is held down: `10ms` to `200ms` (default `50ms`). A key held longer starts repeating. |

Its parameters can use `input`, `env`, `secret` and `os` references, as
any session's can. Pre-flight checks, before anything is set up, that the
node is one of the environment's and that it can host a console: a node
of another type, one without `console: {qmp: true}`, or a run with no
environment refuses the run with exit `2`. `dart validate` checks the
parameters, but cannot check the node: a procedure names no environment
until it runs.

There is no default console session: a console action or assertion names
its session, and `dart validate` reports one that does not.

The session opens the first time a step uses it, once per run, or per
case in `dart test`, and closes after the last step, before the
environment is cleaned up, like any session. It connects to QEMU afresh
for each action, so it lasts through a reboot of the guest, which
restarts QEMU with a new socket: a step after `console.press` with
`ctrl-alt-delete` waits for the console to come back.

### Console actions

| Action | Parameters | What it does |
|---|---|---|
| `console.type` | `text` | Types the text as a US keyboard would: a newline presses Enter, a tab Tab. Text a US keyboard cannot type, such as `é`, is an error. |
| `console.press` | `keys` | Presses keys one after another: a key or a list, each a key or chord such as `ret`, `esc`, `tab`, `up`, `f2`, `ctrl-c`, `alt-f2` or `ctrl-alt-delete`, as the legacy console step names them. |

Both take `session`, required, and `timeout`: how long the keys may take
to go out (default `60s`).

**Secrets.** Text from a secret, `text: "{{secret.root_password}}\n"`,
is typed but never recorded: the result marks the action `secret: true`
instead of keeping its text. DART also adds the value to the node's
record of what was typed, so it is replaced with `[REDACTED]` in every
screen text it reports later, from any step, on the node, even when the
guest echoes it. The run's other secrets are cleared from screen text
the same way. The screen is searched as one stream of full-width rows,
so a secret that wraps from one row to the next is found, and
`[REDACTED]` stands in each row for its part. A piece of a secret, eight
characters or longer, cut off by the screen's edge is cleared too, but
only at the very edge: the end of one that starts the screen's first
cell, its start scrolled away, and the start of one that is the last
text shown. A shorter piece, or one anywhere else, stays.

Redaction is only of what leaves DART: an assertion's actual text, the
`console/<step>-failure.txt` evidence, the run's results and logs.
`console.text` matches the screen as it is, so a secret that starts or
ends with the text an assertion waits for, such as a password beginning
`root`, does not hide that text from it. An error while typing a secret withholds its details,
which could quote it. A [screenshot](#screenshots) cannot be redacted: a guest that
shows the secret shows it in the picture.

### `console.text`

`console.text` reads the screen, again and again until it shows the text
or its timeout ends, so it waits as well as checks:

| Parameter | Meaning |
|---|---|
| `contains` | Text on the screen. |
| `matches` | A regular expression (RE2) the screen's text matches. The screen is its rows joined with newlines, so `(?m)` makes `^` and `$` match at each row. |
| `session` | The console session to read: by default the one the step's console action runs in. Required on any other step, and in an outcome's assertions: `dart validate` reports one that has none. |
| `timeout` | How long to keep reading before it fails (default `5s`). |

Give one of `contains` and `matches`. It reads the screen every half
second; each read runs a command in the guest, and is bounded by the
timeout, so a guest that does not answer cannot hold the step longer.
At a [decision point](#outcomes-and-decisions) it reads once a round,
and the decision's own timeout bounds the polling, as it does a browser
assertion's: a step can wait for an installer to show either its next
question or a known error. Unlike a browser assertion, it opens its
session when no step has yet, as reading a screen changes nothing.

A `console.text` that fails reports the screen it last read, with the
virtual terminal, and why the last read failed, if it did.

### Console evidence

A console step that fails leaves the text of its session's screen in
`console/<step id>-failure.txt`, redacted: the run's secrets become
`***`, and what was typed from a secret on the node `[REDACTED]`. A step
that used several sessions names the file
`console/<step id>-<session>-failure.txt` for each but the first. A
`capture.screenshot` of a console step is a PNG of the whole display,
in `screenshots/`, as a browser step's is; like any screenshot, it is
not redacted.

## Suites

```yaml
version: 1
kind: suite
id: authentication.regression
cases:
  - id: valid-credentials
    procedure: authentication.login
    inputs:
      username: test-admin
      password: "{{secret.admin_password}}"
    expect:
      outcome: success
  - id: invalid-password
    procedure: authentication.login
    inputs: { username: test-admin, password: incorrect-password }
    expect: { outcome: invalid-credentials }
```

Run a suite with [`dart test`](#suites-and-dart-test).

- **`procedure`:** each case names a procedure, which must be among the
  files given to `dart validate`.
- **`expect.outcome`:** must be one of that procedure's outcomes. Without
  `expect`, the case expects the default outcome.
- **`inputs`:** every input a case gives must be declared by the procedure,
  and every required input must be given.
- **Values:** values must match the input's type and enum, unless they are
  a `{{...}}` reference.
- **References:** a suite can use `env`, `secret` and `os`. It cannot use
  `input` or `steps`, which only mean something inside a procedure.
