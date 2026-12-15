# Phase 1 proof of concept

The [Phase 2 proof of concept](poc-phase-2.md) adds the browser to this
workflow, in a suite of its own; this one is unchanged.

The proof of concept runs the workflow of the
[evolution plan](design/evolution-plan.md), section 20.1, against a small
application built for the purpose, the **fixture app**. Phase 1 covers
the parts of the workflow that need no browser and no generated guide.
They run unchanged on this machine and in an LXD container, and CI runs
the local variant on every pull request.

Everything is in [`examples/fixture-app/`](../examples/fixture-app):

```text
examples/fixture-app/
├── main.go, server.go, store.go, templates/   the app
├── env-local.yaml       the app on this machine
├── env-lxd.yaml         the app in an Ubuntu container on LXD
├── poc.yaml             the suite
├── procedures/          one procedure per operation, and their scripts
└── negative/            procedures that must fail, and check.sh, which runs them
```

## The fixture app

One static Go binary, with no CGO and no dependencies outside this
repository's module. Its pages are rendered on the server from embedded
templates. Build it with `make fixture-app`, which writes
`bin/fixture-app`.

| Flag | Meaning |
|---|---|
| `--listen addr` | Where to listen (default `127.0.0.1:8088`). |
| `--data file` | The JSON file deployments are kept in (default `fixture-data.json`). Every change replaces it whole: a new file is written, then renamed over the old one. |
| `--max-deployments N` | The quota: creating one more answers `429` (default `0`, no limit). |
| `--ready-after duration` | `/api/health` answers `503 {"status":"starting"}` for this long after start. |
| `--clock time` | A fixed RFC 3339 time for every `created_at`, for reproducible output. |
| `--token value` | The API's write token (default `$FIXTURE_TOKEN`). With none, every write is refused. |
| `--admin-password`, `--disabled-password` | The passwords of the two fixture users, `admin` and `disabled` (default `$FIXTURE_ADMIN_PASSWORD`, `$FIXTURE_DISABLED_PASSWORD`). A user without a password cannot sign in. |

| Endpoint | Answers |
|---|---|
| `GET /api/health` | `200 {"status":"ok"}`, or `503 {"status":"starting"}` during `--ready-after`. |
| `GET /api/deployments` | `200 [{"id","name","created_at"}]`, oldest first. |
| `POST /api/deployments` | With `Authorization: Bearer <token>` and `{"name": "..."}`: `201` and the deployment. `401` without a valid token, `400` for a bad body or a name that is empty or over 64 characters, `409` for a name in use, and `429 {"error":"Deployment limit reached"}` at the quota. A refused create leaves nothing behind, in memory or in the file. |
| `GET /api/whoami` | `200 {"user":"admin"}` with the `fixture_session` cookie a sign-in sets, `401` without one. An HTTP session uses it to check its cookie without reading HTML. |
| `GET /login`, `POST /login` | The sign-in form. Wrong credentials show "Invalid username or password" (`401`); the `disabled` user sees "Account disabled" (`403`). |
| `GET /deployments` | The list. Signed out, it redirects to `/login`. |
| `GET /deployments/new`, `POST /deployments/new` | The create form, with the API's errors shown on the form. |

The pages are for Phase 2's browser driver; the proof of concept uses the
API.

## The suite

`poc.yaml` has eight cases. Each runs one procedure:

| Case | Procedure | What it does | 20.1 step |
|---|---|---|---|
| `install` | `fixture.app.install` | Runs the environment's `install_command`: on this machine it checks the binary is built; on LXD it pushes it into the container. | 1 |
| `start` | `fixture.app.start` | Clears earlier data, and starts the app in the background with a quota of 1 and `--ready-after 3s`, recording its pid. A script step. | 1 |
| `wait-ready` | `fixture.app.wait-ready` | A script polls `/api/health` on the node until it answers `200`, and prints `{"status","ready_at","attempts"}`; its retries need `idempotent: true`. Then a request from DART's machine checks the same. | 2, 12 |
| `create` | `fixture.deployments.create` | Creates `campus-1` through the API, then checks it two independent ways: the API lists it, and the data file on the node holds it. | 7, 8 |
| `restart` | `fixture.app.restart` | Stops the app and starts it again on the same data. | 8 |
| `persisted` | `fixture.deployments.check` | Checks `campus-1` survived the restart, through the API and in the file. | 8 |
| `over-quota` | `fixture.deployments.create` | Creates `campus-2` beyond the quota. The `create` step decides the `quota-exceeded` outcome (`429` and the error message); its `then:` step checks that `campus-2` was not created. The case expects that outcome. | 11 |
| `stop` | `fixture.app.stop` | Stops the app through its pid file, and checks nothing answers on its port. | 13 |

The environment's cleanup removes the container on LXD (20.1 step 13).
Every run writes a portable record (step 9).

**The cases depend on each other.** They share one app and one data file,
and each relies on what the ones before it left: `create` needs the app
`start` started, `over-quota` needs the deployment `create` made. The
evolution plan (8.4) warns against hidden reliance on order, so the
dependencies are written down: each procedure names the one it runs
after in `requires:`. `dart validate` checks those names only so far:
it rejects a cycle, and warns about a name that is not a loaded
procedure. It does **not** check that the suite lists its cases in an
order that honours `requires:`; moving `wait-ready` above `install` in
`poc.yaml` still validates cleanly. The order is the suite's, as
written. `dart test` runs the cases in that order, and runs every case
whatever the others do, so `stop` runs even when a case fails.

Self-contained cases, each starting and stopping its own app, would be
independent of order, but would also re-run the slow parts in every
case and lose the point of one shared environment. That shape needs a
way for a case to run prerequisites, which Phase 1 does not have.

**`app.stop` is the suite's last case, not a `then:` step.** `then:`
steps run only when a procedure ends with a non-default outcome, so they
cannot clean up after a run that succeeds. As a case, `stop` runs after
every other case, whatever they did. The local app is a process outside
any environment's cleanup, so a run that is canceled or crashes before
`stop` can leave it running: CI stops it through its pid file
afterwards.

**One suite for both environments.** Both environments name their node
`app`, and both give it an `ipv4` fact: LXD reports the container's
address, and the local environment gives `127.0.0.1` as a configured
fact. So every URL is `http://{{env.nodes.app.ipv4}}:{{env.port}}`, and
the procedures name the node `app`, whatever the environment. The values
that differ are in the environment files:

| Value | `env-local.yaml` | `env-lxd.yaml` |
|---|---|---|
| `port` | `8088` | `8088` |
| `listen` | `127.0.0.1:8088` | `0.0.0.0:8088`, so DART's machine can reach it |
| `binary` | `../../bin/fixture-app` | `/usr/local/bin/fixture-app` |
| `state_dir` | `.fixture-state` (git ignores it) | `/var/lib/fixture-app` |
| `install_target` | `app` | `local` |
| `install_command` | checks `bin/fixture-app` exists | `lxc file push` of `bin/fixture-app` into the container |

Commands on a local node run in its environment file's directory, so the
relative paths hold wherever `dart` is started from. Script steps run in
a directory of their own, so each procedure that runs a script first
turns these paths into absolute ones with a `cli.exec` step.

## Running it

### On this machine

Linux, with `curl` or `wget`:

```bash
make fixture-app
go build -o bin/dart ./cmd/dart
umask 077; echo "fixture_token: $(openssl rand -hex 16)" > fixture-secrets.yaml
bin/dart test examples/fixture-app/poc.yaml --path examples/fixture-app \
  --env examples/fixture-app/env-local.yaml --secrets fixture-secrets.yaml
```

The app listens on `127.0.0.1:8088`, which must be free. Its data and log
are in `examples/fixture-app/.fixture-state/`.

### On LXD

The same suite, with the other environment:

```bash
bin/dart test examples/fixture-app/poc.yaml --path examples/fixture-app \
  --env examples/fixture-app/env-lxd.yaml --secrets fixture-secrets.yaml
```

This needs LXD running on the machine DART runs on, and **the `lxc`
CLI**. DART has no action to copy a file onto a node yet, so the
`install` case pushes the binary into the container with `lxc file
push`, run on this machine. It names the LXD project, `dart-fixture`,
which must match the project in the environment's `lxd` block. The
container is `ubuntu:noble`, created in that project for the run and
removed after it.

### The negative checks

```bash
examples/fixture-app/negative/check.sh bin/dart fixture-secrets.yaml negative-records
```

Each check is a separate `dart run` against a freshly started app,
checked by its exit code:

| Check | Exit | Shows |
|---|---|---|
| `fixture.deployments.create` with a name in use | `3` | The API answers `409`, which neither the step's assertions nor `quota-exceeded` describe: the run is `unclassified`, and fails. |
| `fixture.negative.broken-assertion` | `1` | A deliberately wrong assertion fails, and the record keeps the response it judged. |
| `fixture.negative.manual-check` | `4` | A manual step in a non-interactive run is `blocked`, and the run is `incomplete`, not passed. |
| `fixture.negative.bad-claim` | `5` | A script claiming an outcome its step does not decide is an error. |
| The token | | The API token appears in no record and no output. |

It runs on this machine only: every `dart run` sets its environment up
and cleans it up, so on LXD each run would get a new, empty container.

### In CI

The `test` job builds the fixture app, runs the suite against
`env-local.yaml` with a token made for the run, runs the negative
checks, and uploads every record as the `poc-run-records` artifact. The
LXD variant is not run in CI.

## Against the acceptance criteria

The criteria of the evolution plan, section 20.2:

| Criterion | Phase 1 | How |
|---|---|---|
| A single procedure is intelligible to a human or agent without DART installed. | Met | Each procedure is a short YAML file of titled steps, with the assertions next to the actions they check; `deployments-create.yaml` is the example. |
| DART can execute it deterministically and evaluate explicit assertions. | Met | The app's quota, startup delay and fixed clock make every run the same, down to the IDs and `created_at`. Every check is an assertion in the YAML. |
| The same run verifies behavior across the browser and API interfaces. | Partly | The API, and the data file on the node. The browser is Phase 2. |
| Screenshots and structured results are tied to stable procedure and step IDs. | Partly | Results, events and logs are keyed by procedure and step IDs. Screenshots are Phase 2. |
| Generated documentation uses real artifacts from a compatible successful run. | Deferred | Phase 3. |
| Documentation can be regenerated without rerunning the application. | Deferred | Phase 3. The record already keeps what it will need: the definitions as they ran, and every step's result. |
| Internal verification steps can be excluded from user-facing output. | Deferred | Phase 3, with generated documentation. |
| A deliberately broken assertion causes a test failure and preserves diagnostic evidence. | Met | `negative/broken-assertion.yaml`: exit `1`, and `results.json` keeps the response and the assertion's expected and actual values. |
| The negative scenario passes only when the run ends with its expected named outcome. A run that matches no outcome is reported as `unclassified` and fails. | Met | The `over-quota` case expects `quota-exceeded`, whose `then:` step checks nothing was left behind. A duplicate name ends `unclassified`, exit `3`. |
| A script step's outputs are asserted in YAML, and a script reporting an outcome not listed in its step's `decide:` is an error. | Met | `wait-ready` asserts `$.status` and records `ready_at` and `attempts`; `negative/bad-claim.yaml` exits `5`. |
| A manual step in a non-interactive run is marked `blocked`, and the run ends `incomplete`, not passed. | Met | `negative/manual-check.yaml`: exit `4`. |
| Failed runs do not silently publish new verified documentation. | Deferred | Phase 3: nothing is published yet. |
| Sensitive inputs are not present in published artifacts or ordinary result output. | Met | The token reaches the app through a secret and is never written to the record: the request's `Authorization` header and the script's inputs are not recorded, and any output that did carry it would be redacted to `***`. The negative checks look for the token in every file of every run directory, and CI's uploaded records do not contain it. |
| Existing representative DART tests continue to work or have a documented migration path. | Met | CI checks every legacy example suite, and the legacy runner's output was compared before and after the Phase 1 changes. |

20.1 steps 3 to 6 (sign in, create through the UI, screenshots, see it
in the UI) are Phase 2, and step 10 (a Markdown guide) is Phase 3.

## A run

On this machine:

```text
$ bin/dart test examples/fixture-app/poc.yaml --path examples/fixture-app \
    --env examples/fixture-app/env-local.yaml --secrets fixture-secrets.yaml
fixture.poc Fixture app proof of concept

  environment set up: ✓ app  4ms

  ✓ install  fixture.app.install  outcome success  passed  58ms
  ✓ start  fixture.app.start  outcome success  passed  442ms
  ✓ wait-ready  fixture.app.wait-ready  outcome success  passed  2811ms
  ✓ create  fixture.deployments.create  outcome success  passed  153ms
  ✓ restart  fixture.app.restart  outcome success  passed  769ms
  ✓ persisted  fixture.deployments.check  outcome success  passed  126ms
  ✓ over-quota  fixture.deployments.create  outcome quota-exceeded  passed  114ms
  ✓ stop  fixture.app.stop  outcome success  passed  371ms
  environment cleaned up: ✓ app  0s

passed in 4856ms: 8 passed
run-20261215T045312Z-357fa8 recorded in dart-artifacts/run-20261215T045312Z-357fa8
```

On LXD, the container's setup and removal add about 17 seconds:

```text
  environment set up: ✓ lxd platform, ✓ local, ✓ app  15.203s
  ...
  environment cleaned up: ✓ local, ✓ app, ✓ lxd platform  1.495s

passed in 24079ms: 8 passed
```

### The run's record

```text
dart-artifacts/run-20261215T045318Z-992ac4/
├── manifest.json        kind suite; the environment (id, file hash, git commit, nodes, cleanup mode),
│                        the env values, the secret's name (never its value), each case's directory
├── events.jsonl         suite.started, environment.setup.*, case.started/finished per case,
│                        environment.cleanup.*, suite.finished
├── results.json         the suite's result: each case's status, verdict and outcome
├── junit.xml            one testcase per case
├── environment.json     the nodes, their types and facts: app's ipv4 is the container's address
├── definitions/         the suite, every procedure, their scripts, and the environment, as they ran
└── cases/
    ├── wait-ready/
    │   ├── results.json         the script's document: {"status": "ok", "ready_at": "...", "attempts": 7}
    │   └── logs/wait.stderr.log the script's progress: "try 1: status 503" ...
    ├── create/results.json      the POST's 201 response; the data file as the node held it, and the
    │                            json.contains that found campus-1 in it
    ├── over-quota/results.json  "decision": {"result": "outcome", "step": "create", "outcome": "quota-exceeded"},
    │                            the 429 response, and the then: step no-partial-deployment
    └── ...                      each case's own manifest, events, results and definitions
```

Worth a look:

- `cases/over-quota/results.json`: the `create` step's assertions failed
  (`201` expected, `429` given), the `quota-exceeded` set passed, and
  the `no-partial-deployment` step ran and passed. A request's
  `Authorization` header is not recorded.
- `cases/wait-ready/logs/wait.stderr.log`: the `503`s while the app
  started.
- `manifest.json` → `secrets`: `["fixture_token"]`, with no value
  anywhere in the record.

## Follow-ups

- A `file.push` action, or `files:` on script steps, to replace
  `install_command`, so the LXD variant needs no `lxc` CLI and works with
  any node type.
- `--resume` for procedures (Phase 6), which would let a kept environment
  be reused.
- The browser steps (Phase 2), against the fixture app's pages: done, in
  the [Phase 2 proof of concept](poc-phase-2.md). The generated guide is
  Phase 3.
