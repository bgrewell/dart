# Procedures and `dart validate`

Procedures are DART's versioned definition format. A procedure describes an
operation: typed inputs, ordered steps, and the named outcomes it can end
with. A suite runs procedures with specific inputs and checks the outcome
each case expects. The format is described in the
[evolution plan](design/evolution-plan.md), section 8.

This release reads and validates the format. Nothing executes yet:
`dart run` and `dart test` come in later releases. Legacy suites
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
| `env.<name>` | A value from the environment definition. | No |
| `secret.<name>` | A secret, resolved at run time. | No |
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
