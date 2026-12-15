# Procedures, `dart validate` and `dart run`

Procedures are DART's versioned definition format. A procedure describes an
operation: typed inputs, ordered steps, and the named outcomes it can end
with. A suite runs procedures with specific inputs and checks the outcome
each case expects. The format is described in the
[evolution plan](design/evolution-plan.md), section 8.

`dart validate` checks definitions, and `dart run` runs a procedure on the
local machine with the `cli.exec` and `http.request` actions. Running
suites (`dart test`), decisions, script and manual steps, and environment
files come in later releases; `dart run` refuses a procedure that uses
them before anything runs. Legacy suites (`dart -c suite.yaml`) are
unchanged and are checked with `--check`.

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

- **Directories:** in a directory, `dart validate` reads every `*.yaml` and
  `*.yml` file that declares `kind: procedure` or `kind: suite`, or that has
  `version: 1`, so a misspelt or missing kind is reported rather than
  skipped. Other YAML files are skipped: legacy suites, compose files
  (`version: "3"`) and Kubernetes manifests. Hidden directories are
  skipped. An empty file is skipped with a warning. A directory with no
  definitions at all gives the warning "no procedures or suites found".
- **Files:** a file named on the command line must be a procedure or a
  suite.
- **Only the paths given are read.** A suite whose procedures live in
  other files needs those files, or their directory, on the command line.
- **Output:** one line per problem, as `path:line:col: error|warning:
  message`, then a summary line.

  ```text
  login.yaml:18:14: error: decide of step "submit" names outcome "locked", which is not defined (outcomes: invalid-credentials)
  invalid: 1 procedure, 0 suites; 1 error, 0 warnings
  ```

  With `--format json` the result is one JSON object: `valid`,
  `procedures`, `suites`, `errors`, `warnings` and `issues`. Each issue has
  `file`, `line`, `column`, `severity` and `message`.
- **Exit codes:** `0` when there are no errors (warnings are allowed), and
  `2` for invalid definitions or a usage error.

Warnings flag things that may be intentional:

- a `requires:` entry that names no loaded procedure;
- an outcome no step decides;
- an action step that decides outcomes but has no assertions of its own.

## Running a procedure

```bash
dart run login.yaml --input user=ada            # a file
dart run auth.login --path ./procedures         # an id, found under --path
dart run login.yaml --format json               # the result as JSON
```

| Flag | Meaning |
|---|---|
| `--input name=value` | A procedure input; repeatable. The value is converted to the input's type: `integer`, `number`, or `boolean` (`true` or `false` only). Everything after the first `=` is the value. Inputs not given take their defaults; a missing required input is an error. |
| `--env-value name=value` | The value of `{{env.name}}`; repeatable. Environment files take over in a later release. |
| `--secrets file` | A YAML file of `name: value` secrets for `{{secret.name}}`. |
| `--path dir` | Where to look for a procedure given by id (default `.`). |
| `--artifacts-dir dir` | The run record's directory, which must be new or empty: a directory that already holds files is refused (exit `2`). The default is `dart-artifacts/<run id>/`. See [Run record](#run-record). |
| `--format text\|json` | Output format (default `text`). |
| `--color auto\|always\|never` | Colour in text output (default `auto`: on a terminal, unless `NO_COLOR` is set). |
| `-v`, `--verbose` | Show the full stdout and stderr, or response body, of a step that fails. |

Giving the same `--input` or `--env-value` twice is an error.

What happens, in order:

1. **Validation.** The procedure is validated as by `dart validate`, and
   its action and assertion types must exist in this build. Problems are
   printed in the `dart validate` format, and nothing runs.
2. **Run record.** The run directory is created. If it cannot be, nothing
   runs (exit `5`); if it already holds files, nothing runs (exit `2`).
3. **Pre-flight.** The inputs are bound, every `input`, `env`, `secret`
   and `os` reference in the procedure is resolved, and every `cli.exec`
   `target` is checked, including one given by a reference such as
   `{{input.node}}`. Problems, such as a missing required input, an
   unset `env` value, a missing secret, an unreadable secrets file or a
   target with no node, are reported all together, and nothing runs
   (exit `2`). The refused run is still recorded, with completion
   `refused`.
4. **Steps.** The steps run in order. The first step that fails or errors
   ends the run, and the steps after it are skipped. Everything is
   recorded in the run directory as it happens.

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
`started`, `ended`, `duration_ms`, `inputs` and `steps`. Each step has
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

A secret placed in a URL is not URL-encoded for you: one containing `&`,
`/` or `#` is split by the server, and the pieces cannot be redacted.
Encode such a secret before it goes into a URL, or send it in a header.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Every step passed. |
| `1` | An assertion failed. |
| `2` | A usage error, an invalid definition, a run directory that is not empty, or a problem pre-flight found. Nothing ran. |
| `5` | An action or infrastructure error, such as a command that timed out, a request that could not connect, or an output that could not be read; the run was interrupted (Ctrl-C); or the run record could not be created or written. |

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
├── definitions/
│   └── examples/procedures/local-hello.yaml   the procedure, and those it requires
└── files/
    └── <step id>/       files the step captured
```

`files/` exists only when a step captured something.

**Secrets never reach the record.** Everything written passes through
the same redaction as the console, including the copies of definitions
and the text files steps capture, which are redacted as they are stored.
A secret in a captured file's name is replaced with `***` too, with a
warning. A binary file cannot be redacted: it is stored as it is, marked
`"sensitivity": "unredacted-binary"` in the manifest, and `dart run`
prints a warning when the run has secrets. There is no size limit on
captured files yet; text files are read whole to be redacted.

### `events.jsonl`

One JSON object per line, written as each event happens. Every event
has `schema_version` (1), `run_id`, `seq`, `time`, `type`, `procedure`
and `artifacts` (the files the step stored so far, on `action.completed`
and `step.finished`), and, where they apply, `step`, `action`,
`assertion`, `index`, `implicit`, `status`, `duration_ms` and `message`.

| Type | When |
|---|---|
| `run.started` | The run starts. |
| `step.started` | A step starts; `message` is its title. |
| `action.completed` | The step's action ended: `status` is `passed` or `error`. |
| `assertion.completed` | An assertion was judged; `index` is its place in `assert:`, `-1` for an implicit check. |
| `output.extracted` | An output was read: `output` is its name, and `value` its value when short. |
| `step.finished` | A step ended, or was skipped. |
| `run.finished` | The run ended: `status` is the run's status. |

```json
{"schema_version":1,"run_id":"run-20261215T030041Z-142127","seq":3,"time":"2026-12-15T03:00:41.926978073Z","type":"action.completed","procedure":"examples.local-hello","step":"greet","action":"cli.exec","status":"passed","duration_ms":2,"artifacts":[]}
```

### `results.json`

The run's result, exactly as `dart run --format json` prints it (see
[A worked example](#a-worked-example)), including `run_dir`.

### `junit.xml`

One `<testsuite>` for the procedure and one `<testcase>` per step, named
`<step id>: <title>`, with the procedure's id as `classname`. A failed
step has a `<failure>` listing each failed assertion's expected and
found values; a step that errored has an `<error>` with its error; a
skipped step is `<skipped/>`.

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
  "definitions": [{                   // the procedure, then the loaded procedures it requires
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
  "env_values": {},                   // the --env-value values
  "secrets": [],                      // the names of the secrets used, never their values
  "files": [{                         // every file in the record but the manifest
    "path": "files/make/report.txt",
    "kind": "file",                   // record, definition or file
    "source": "execute",              // dart for the record's own files
    "sha256": "…",
    "size": 1832,
    "media_type": "text/plain; charset=utf-8",
    "step": "make",
    "sensitivity": "redacted"         // or unredacted-binary
  }]
}
```

Legacy suites (`dart -c`) keep writing version 1 manifests, unchanged.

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

`capture.screenshot` is not used until browser steps arrive.

## Files

Each file holds one YAML document with one definition:

```yaml
version: 1          # required; the number 1
kind: procedure     # procedure or suite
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
`manual` or `script`. Step IDs are unique across the whole procedure,
`then:` steps included.

| Key | Meaning |
|---|---|
| `id`, `title`, `description` | Identity and the text documentation renders. |
| `action` | `{type: <dotted.name>, ...}`. The other keys are parameters, and the type defines what they mean, `target:` included. |
| `manual` | A step a person carries out (below). |
| `script` | A program run under the JSON contract (below). |
| `assert` | A list of assertions, each `{type: <dotted.name>, ...}`. |
| `decide` | The outcomes that can occur at this step (below). |
| `outputs` | Names mapped to JSONPath expressions starting with `$`. |
| `capture` | `screenshot: <name>` and `files: [...]`. |
| `documentation` | `include: false` leaves the step out of generated guides. |

### Manual steps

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

- `instructions` is required.
- An `answers` entry maps an answer to an outcome, and that outcome must be
  listed in the step's `decide`.
- `mutates` and `destructive` are optional. Without them, the step counts
  as one that mutates.

### Script steps

```yaml
- id: wait-for-cluster
  title: Wait for the cluster to settle
  script:
    run: ./scripts/wait-ready.sh    # or playwright: ./topology.ts#placeGnb
    target: control-plane
    timeout: 15m
    idempotent: true
    mutates: false
    destructive: false
    inputs:
      expected_nodes: "{{env.node_count}}"
  outputs:
    ready_at: $.ready_at
```

- A script step gives exactly one of `run` or `playwright`.
- `idempotent`, `mutates` and `destructive` are required, as true or
  false. DART cannot infer them.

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
| `env.<name>` | A value for the environment; `--env-value` for now. | No |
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
refuses to run a procedure that uses one.

### `cli.exec`

Runs a shell command (`/bin/sh`) on a node.

| Parameter | Meaning |
|---|---|
| `command` | Required. The command. |
| `target` | The node (default `local`, the only node until environment files arrive). |
| `env` | A mapping of environment variables for the command. |
| `workdir` | The directory to run in. |
| `timeout` | How long to wait, such as `30s` (default: no limit). A command that times out is an error; it is not killed. |

It records the exit code, stdout, stderr and duration. If stdout is JSON,
it is the step's document, which outputs and the `json.*` and
`output.equals` assertions read. A step with no `cli.exit_code` or
`cli.exit_code_not` assertion gets an implicit `cli.exit_code` of `0`,
shown as `(implicit)`.

### `http.request`

Sends an HTTP request from the machine DART runs on.

| Parameter | Meaning |
|---|---|
| `url` | Required. The URL. |
| `method` | `GET` (default), `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE` or `OPTIONS`. |
| `headers` | A mapping of request headers. |
| `body` | A string, sent as it is; or a mapping or list, sent as JSON with `Content-Type: application/json`. |
| `timeout` | How long to wait for the response (default `30s`). |
| `insecure_tls` | Accept any TLS certificate (default `false`). |

It records the status, headers, body and duration. If the body is JSON,
it is the step's document. Any status is a response: a step that cares
about the status asserts `http.status`. A request that cannot be sent,
such as one that cannot connect, is an error.

### Assertions

| Type | Parameters | Passes when |
|---|---|---|
| `cli.<check>` | `value` | The legacy `evaluate` check of the same name passes: `exit_code`, `exit_code_not`, `contains`, `not_contains`, `match`, `regex`, `empty`, `line_count`, `gt`, `lt`, `ge`, `le`, `max_duration`, `json_path`, and the `stderr_*` forms. Only on a `cli.exec` step. |
| `http.status` | `value`: a status or a list | The status is the value, or one of the list. Only on an `http.request` step. |
| `json.contains` | `path`, `value` | Some match of the JSONPath `path` in the document equals `value`. |
| `json.not_contains` | `path`, `value` | No match of `path` equals `value`. |
| `output.equals` | `path`, `value` | `path` matches exactly one value, and it equals `value`. |

The `cli.*` checks behave exactly as in legacy suites. For example, in
`cli.regex` a `$` does not match before the newline that ends stdout
unless the pattern turns on multi-line mode: use `(?m)^ready$`, not
`^ready$`, for a command that prints `ready`.

Numbers compare by value, so `2` equals `2.0`. The `json.*` and
`output.equals` assertions fail when the response or stdout is not JSON.
Paths are [RFC 9535](https://www.rfc-editor.org/rfc/rfc9535) JSONPath,
such as `$.items[*].name`.

### Outputs

```yaml
outputs:
  token: $.access_token
```

Each output is a JSONPath into the step's document and must match exactly
one value. No document, no match, or more than one match is an error that
names the output. Later steps use it as
`{{steps.<step id>.outputs.<name>}}`.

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
