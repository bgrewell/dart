# Phase 0 Audit: DART v0.6.1 Against the Evolution Plan

**Scope:** source-level audit of DART at v0.6.1 (`main` at `f4b82c0`), measured against [the evolution plan](evolution-plan.md) (revision 2).
**Purpose:** decide how Phase 1 is built, and in what order.
**Status:** for review at the end of Phase 0.

This document records what the code does today, where it already fits the plan, where it needs adapting, and where it conflicts with the plan. Where the plan and the code disagree, both are stated; neither is bent to fit the other. Section 9 lists the decisions that need Ben.

## 1. Summary

- DART today is a single-format suite runner: one YAML file, `setup` → `tests` → `teardown`, against nodes provisioned by Docker or LXD/Incus platforms. The infrastructure layer (providers, platforms, checkpoint/resume, cleanup modes, artifact capture, console automation) is solid and well tested. That is most of what the plan calls "providers" and much of the "artifact store".
- The engine is a 1,300-line controller with the lifecycle hard-wired into one `Run()` function. Steps and tests have different interfaces, no stable IDs, no structured action/assertion split, and no notion of an outcome. Bending them into procedures would distort both.
- **Recommendation for 16.7:** build the procedure format and a new, small engine beside the existing controller. Both share the providers, platforms, evaluators, artifact store and capture code, which are reused as they are. Legacy suites keep running on the current controller unchanged through Phase 1. A legacy-to-IR adapter is added once the engine is proven. This is the plan's "adapter / common internal representation" option, done incrementally; it is not a rewrite (section 6).
- **Proof of concept:** a small fixture application in this repository (a web UI with login, a REST API and file-backed persistence), runnable on a local node and in an LXD container. Aether Ops is the second target, once the browser driver exists (section 7).
- **Phase 1** splits into nine ordered PRs. The first runnable procedure, a CLI and HTTP procedure on a local node, lands in PR 3 (section 10).
- **Biggest risks:** commands cannot be cancelled today; `Node.Execute` has no stdin, which the script contract needs; and CI runs no Go tests at all (section 8).

## 2. Current architecture

### 2.1 Config format

- **One document type.** The top-level keys are `suite`, `vars`, `docker`, `lxd`, `nodes`, `setup`, `tests` and `teardown` (`internal/config/config.go:48`). There is **no version field**. Unknown keys are silently ignored, except inside `doc:` blocks and per-type `options`, where factories reject them.
- **Load pipeline** (`config.go:252-353`):
  1. `!!load_from(dir)` is text splicing, not a YAML tag, and works for top-level keys only.
  2. `{{var.x}}` / `{{env.X}}` are substituted in the raw YAML text (`env.` means the **process environment**).
  3. The YAML is unmarshalled.
  4. Source locations are extracted.
  5. `validate*` runs: node names, node references, LXD IPv6 and addresses, checkpoints, docs, LXD project networks.
  6. Multi-node entries are expanded.
- **Validated later:** node, step and test `type` values and option shapes are validated only when the factories run, which in a real run happens after the infrastructure is up. `--check` runs the factories early, against stand-in nodes.
- **Steps** are `{name, node, step: {type, options}, doc}`; there are 20 step types.
- **Tests** are `{name, node, type, options, setup[], teardown[], skip_if, skip_unless, retry, tags, doc}`; there are 12 test types.
- Neither has a stable ID; `doc.id` is optional and documentation-only.

### 2.2 Engine

- `cmd/dart/main.go` wires the components with fx. `TestController.Run()` (`internal/controller.go:573-1096`) runs these stages in order:
  1. platform setup;
  2. resume preflight;
  3. node setup or resume;
  4. fact gathering;
  5. step and test construction;
  6. setup steps;
  7. tests;
  8. teardown steps;
  9. cleanup by mode (`created` / `none` / `all`);
  10. reports.
- **Everything is sequential.** There is no `context.Context`, so nothing is cancellable.
- **Error semantics differ by stage:**
  - a failed setup step aborts the run;
  - a failed test check is counted, and only `-s` aborts;
  - any test *error* aborts, including a test-level teardown command error;
  - the first failing teardown step skips the remaining teardown steps;
  - deferred cleanup removes nodes and platforms but never runs user teardown steps.
- **Exit codes:** 0 (pass, `--check` valid, `--version`); 1 (any failure, config error or flag error); 2 (unexpected positional argument).

### 2.3 Providers

| Type | Connects | Execute | env / shell / sudo / workdir | Capabilities |
| --- | --- | --- | --- | --- |
| `local` | n/a | go-execute, streams | all four; workdir = suite directory | none |
| `ssh` | at construction (bastion: one hop) | new session per command | none; login shell and home directory | reboot |
| `docker` | lazily, via the shared client | `sh -c` via the exec API | env at container creation only | network facts |
| `docker-compose` | lazily | `sh -c`, **no debug streaming** | from the compose file | none |
| `lxd` / `lxd-vm` | at construction, own client or the platform's | `<shell> -c` via the exec API | shell only (`exec_opts.shell`) | reboot, snapshot, console (VM), resume, file reader, network facts |

- **Incus** is supported through the same `lxd` node types: the canonical LXD Go client against the Incus socket, which is detected automatically (`internal/platform/detect.go`). `ubuntu:X` image names are rewritten for Incus. There is no separate Incus node type.
- **Platforms:** the Docker platform creates networks and builds images. The LXD platform creates the project, networks and profiles, with rollback, adoption and resource ownership.
- **Interface.** `Node` is `Setup / Teardown / Execute(cmd string, ...ExecutionOption) / Close` (`pkg/ifaces/node.go:18`). Optional capabilities are small interfaces (`Snapshotter`, `Resumer`, `Rebooter`, `FileReader`, `ConsoleCapable`, `NetworkInspector`), with a capability table in `pkg/nodetypes/capabilities.go`.
- **Inconsistencies that matter for the plan:**
  - **Per-call options are ignored.** No caller passes per-call `ExecutionOption`s, and only `local` would honour them. env, workdir and sudo per command do not exist outside `local`.
  - **No stdin.** `Execute` takes a command string only.
  - **Timeouts do not stop commands.** `ExecuteWithTimeout` stops waiting but does not kill the remote command.
  - **File transfer** is native on `local`, the LXD file API for reads on `lxd`, and base64 over `Execute` everywhere else.

### 2.4 Lifecycle stages

- **Suite stages:** platform → node → facts → setup steps → tests → teardown steps → node cleanup → platform cleanup.
- **Per test:** `setup:` / `teardown:` shell commands (exit codes not checked), `skip_if` / `skip_unless`, and `retry {timeout, interval}`, which reruns the command and its evaluations.
- **Steps** have no skip, retry, tags or evaluations.
- **Checkpoint/resume** covers setup only: a `checkpoint` step snapshots nodes, and `--resume <name>` skips to it.

### 2.5 Variables and output extraction

There are three unrelated mechanisms:

1. **`{{var.x}}` / `{{env.X}}`:** raw-text substitution at load time, over the whole document.
2. **`{{ fact "node" "name" }}`:** Go `text/template` rendering after node setup, applied to step options, test options and test setup/teardown commands.
3. **`{{capture.x}}`:** produced only by `execute` tests (`capture:` and `extract:` with `jsonpath` or `regex`), stored suite-wide per iteration. It resolves only in test commands, `http_request` URLs and headers, and skip conditions. It does **not** resolve in steps (where it reaches the shell verbatim) or in test setup/teardown commands.

**Evaluators** (`internal/eval`): `exit_code`, `exit_code_not`, `match`, `stderr_match`, `contains`, `not_contains`, `stderr_contains`, `regex`, `stderr_regex`, `empty`, `stderr_empty`, `line_count`, `gt` / `lt` / `ge` / `le`, `max_duration` and `json_path {path, equals}`. They are keyed in a map, so each can appear only once per test. Test types add their own checks, such as `status_code` and `packet_loss`, and extracted values take comparators (`gt`, `within` with a tolerance, and so on).

### 2.6 Reporting

- **Console:** a single `StandardFormatter` with spinners. `--log` writes a clean transcript.
- **Reports:** `--report junit:…,json:…` covers tests only; setup and teardown never appear. The JSON report has no version field, and both writers use non-atomic writes.
- **Artifacts:** `dart-artifacts/<suite>-<ts>/` holds files named by ID, written with O_EXCL. Execute steps and tests get `DART_ARTIFACTS_DIR`. `manifest.json` (`manifest_version: 1`) lists entries in run order with phase, status, doc metadata and per-file sha256. It is written atomically, and also on abort.

### 2.7 Tests and how to run them

- **Size:** 111 test files and 632 test functions. All are unit or in-process tests: `MockNode`, an in-memory fake LXD `InstanceServer`, fake Docker API clients, an in-process SSH server, `httptest` servers, a unix-socket QMP fake, and real `/bin/sh` for local nodes.
- **No test needs Docker or LXD.** There are no build tags, no golden files and no e2e suite. Two LXD node tests dial whatever socket the host has and accept either result.
- **Run:** `go test ./...` (add `-race` for concurrency checks). The Makefile has **no test target**.
- **CI runs no Go tests, vet, lint or `--check`.** The three workflows build the docs site, cut releases on `v*` tags, and run SBOM and vulnerability scans.
- **Coverage is strong where the plan builds:** `internal` (controller) 83%, config 85%, eval 87%, artifacts 88%, capture 82%, steptypes 81%, testtypes 84%, console 95%, report 92%. It is weak in `internal/lxd` (37%), `internal/docker` (32%), facts (36%), platform (22%) and `cmd/dart` (2%).
- **Examples:** all 21 suite examples pass `--check`. Two fragments fail it: `examples/sections/nodes/nodes.yaml` (stale options) and `examples/test_types/*.yaml` (bare test lists with no suite). No example is run in CI.

## 3. What is reusable as is

| Component | Where | Role in the plan |
| --- | --- | --- |
| Node providers and capability interfaces | `pkg/nodetypes`, `pkg/ifaces` | **Providers** (16.3) and the CLI/shell driver's transport. |
| Docker and LXD/Incus platforms, project/network/profile lifecycle, adopt/ownership | `internal/docker`, `internal/lxd` | Environment provisioning (7, 16.3). |
| Checkpoint/resume and cleanup modes | `internal/resume.go`, `pkg/nodetypes/lxd_resume.go` | Durable recovery groundwork (10.2, Phase 6). |
| Evaluators | `internal/eval` | Assertion implementations for CLI output (`exit_code`, `contains`, `regex`, `json_path`, ...). |
| Artifact store, recorder, IDs, manifest writer | `internal/artifacts`, `internal/artifactid` | Event and artifact store (16.5), with per-file sha256 already in place. |
| Node-side file capture | `internal/capture` | The script contract's artifact directory (8.7) and collection of files from targets. |
| Console (QMP keys, screen text, screenshots, redaction) | `internal/console`, `pkg/nodetypes/lxd_console*.go` | A driver for VM consoles (manual-step evidence, installer flows). |
| Facts and network inspection | `internal/facts` | Environment values (`{{env.*}}` in procedures). |
| `http_request`, `dns_request`, `tls_cert`, `port_check`, `ping` probes | `pkg/steptypes`, `pkg/testtypes`, `internal/probe` | Seeds of the HTTP and network drivers. |
| Located config errors (file and line, snippet) | `internal/config/errors.go`, `locations.go` | `dart validate` error quality. |

## 4. What needs adapting

1. **Execution transport.**
   - **stdin:** the script contract (8.7) sends JSON on stdin, which `Execute` cannot do. Phase 1 can write the input to a temporary file on the target and redirect it. This works on every provider today, using the base64 file path or the LXD file API. A native `StdinExecutor` capability can come later.
   - **Cancellation and kill-on-timeout:** needed for script timeouts and `decide:` polling (17: isolation, timeouts, cancellation). The engine passes a `context.Context`. Each provider gets a kill path: the process group locally, a signal for SSH, the exec API's control channel for LXD and Docker. Until a provider has one, the timeout is reported as an error and documented as "not killed".
   - **Per-call env and workdir:** add them as the shell prefixes the capture code already uses, uniformly across providers, rather than relying on `ExecutionOption`.
2. **Interpolation.**
   - Procedures need typed, runtime resolution of `input.*`, `env.*`, `secret.*` and step outputs, applied to parsed values.
   - The legacy raw-text pre-substitution cannot be reused. It runs before parsing, cannot see step outputs, and would put secret values into YAML text.
   - The new resolver is one function with explicit namespaces and redaction of `secret.*` values everywhere they could be printed or recorded.
3. **Results.**
   - Legacy results are `map[string]*EvaluateResult` per test, with a pass/fail/ran/skip/error status.
   - The plan needs per-step action, assertion and observation results with IDs; a run status separate from the outcome name (21.3); and `unclassified`, `blocked` and `incomplete`.
   - This is a new result model in the engine. Legacy keeps its own, and the adapter maps between the two.
4. **Run record.**
   - The existing artifacts directory becomes the run record directory (10): `manifest.json` gains provenance as `manifest_version: 2`, alongside new `events.jsonl` and `results.json` files.
   - Legacy runs keep writing `manifest_version: 1` until they run on the new engine.
   - JUnit can be rendered from `results.json`.
5. **Registries.** Steps and tests are static maps of factories. The new engine has one registry of **actions** and one of **assertions**, each with an input schema. That registry is what `dart list` and the published schema (8.1) are generated from.
6. **CLI.**
   - Today DART is flags only, and a positional argument exits with code 2.
   - The plan's subcommands (`dart validate`, `dart run`, `dart test`) can be added by dispatching on the first argument. Without a subcommand, every existing invocation (`dart -c suite.yaml ...`) behaves exactly as today.

## 5. Where the plan and the code disagree

These are stated, not resolved. Section 9 says which ones need a decision.

| # | Plan | Code today | Notes |
| --- | --- | --- | --- |
| C1 | Script files go to `$DART_ARTIFACT_DIR` (8.7). | Execute steps and tests already export `DART_ARTIFACTS_DIR` (plural), shipped in v0.6.0 and documented. | One name should win; exporting both is possible. |
| C2 | `{{env.api_url}}` means a value from the **environment definition** (8.2, 8.5). | `{{env.X}}` means a **process environment variable**, substituted at load. | Same syntax, different meaning. Procedures are a new versioned `kind`, so the meaning can differ per format without ambiguity in a single file, but it will confuse people. |
| C3 | Section 5 says DART has "variable substitution and output extraction" generally. | Output extraction exists only on the `execute` **test**. Steps cannot extract or capture, and captures do not resolve in steps. | The plan's step `outputs:` are new work, not a reuse. |
| C4 | Section 5 lists "setup, execution, evaluation, and teardown stages" as shared. | Steps and tests are different interfaces with different failure semantics (2.2). Steps cannot assert. | The plan's model (an action plus optional assertions on any step) does not map onto steps. |
| C5 | `dart validate` catches definition errors statically (14). | `--check` exists and does this for legacy suites, but step and test option errors are found only by building the factories against stand-in nodes. | `dart validate` for procedures should be purely static (schema plus references). `--check` stays as it is for legacy. |
| C6 | Exit codes distinguish passed, failed, `unclassified` and `incomplete` (14). | 0 and 1, with 2 for a stray positional argument. | New subcommands can use a new scheme; the legacy invocation keeps 0/1/2. |
| C7 | The run record lives at `runs/run-000142/` with `manifest.json`, `events.jsonl`, `results.json`, `junit.xml` (10). | `dart-artifacts/<suite>-<UTC ts>/manifest.json` (v1); reports go wherever `--report` says. | The run directory name and location are conventions. Keeping the timestamped directory and `--artifacts-dir` avoids a second flag. |
| C8 | Retries must not repeat non-idempotent operations (10.2). | Test `retry` reruns the command blindly; steps have no retry; `wait_for` polls. | New-engine retries are gated by the safety flags. Legacy retry is unchanged and documented as such. |
| C9 | Cancellation and timeouts are consistent across drivers (9.1, 17). | No context; timeouts do not kill remote commands. | Section 4.1. |
| C10 | Credentials are secret references, never plaintext (17). | SSH `pass`, sudo `password` and LXD trust tokens are plaintext options (sudo also supports `env_var`). | `secret.*` resolution in procedures; legacy options unchanged. |
| C11 | Steps have stable IDs (8.1). | Steps and tests are identified by name and position; `doc.id` is optional. | The procedure format requires IDs. The adapter derives IDs for legacy entries (slug + position, as the manifest already does). |
| C12 | "Resumable procedures" is Phase 6 (19). | Checkpoint/resume already exists for suite setup on LXD. | Already partly built; worth reusing rather than redesigning. |
| C13 | An SDK exposes the capabilities (14). | `pkg/ifaces` and `pkg/nodetypes` import `internal/*` packages, so no external module can implement or embed them cleanly. | Phase 4 concern. Phase 1 keeps new public types free of `internal` imports so this doesn't get worse. |
| C14 | Section 5 says LXD/Incus. | Correct: Incus works through the `lxd` node types and socket detection. The LXD platform's remote (HTTPS) path has no production caller, so remote LXD works per node but not for platform-managed networks and profiles. | Not blocking. |

**Defects found in passing (pre-existing, on `main`, not fixed here):**

- **LXD wrapper errors are swallowed.** `LxdWrapper` in `cmd/dart/main.go:209-218` returns `nil, nil` when it fails to construct. LXD nodes then connect on their own, and the suite's LXD networks and profiles are silently never created.
- **Certificate paths passed as contents.** LXD `client_cert`, `client_key` and `server_cert` are documented and resolved as file **paths**, then passed to `lxdclient.ConnectionArgs` fields that expect certificate **contents** (`pkg/nodetypes/lxd.go:378-386`, `internal/lxd/wrapper.go:193-198`). Certificate-authenticated remote LXD likely cannot work.
- **Docker `exec_opts` is accepted but never read.** This is documented as a no-op.
- **Two example fragments fail `--check`:** `examples/sections/nodes/nodes.yaml` and `examples/test_types/*.yaml`.

## 6. Recommendation for 16.7: a new engine on a common representation, beside the existing controller

The plan offers three options: extend the current interfaces, introduce adapters onto a common internal representation, or refactor the engine.

**Recommended:** a common internal representation (IR) executed by a new, small engine. It reuses the provider, platform, evaluator, artifact and capture layers directly. The legacy controller stays untouched in Phase 1, and an adapter later translates legacy suites into the IR.

```
procedure / suite YAML ──► internal/procedure (parse, validate, resolve) ──┐
                                                                         ├─► IR ──► internal/engine ──► actions / assertions ──► ifaces.Node (existing providers)
legacy suite YAML ──► internal/config ──► (adapter, later in Phase 1) ──┘                │
        │                                                                                └─► run record (events.jsonl, results.json, manifest v2) via internal/artifacts
        └─► existing TestController (unchanged in Phase 1)
```

**Why not extend the current interfaces:**

- `Step.Run(TaskCompleter) error` and `Test.Run(TestCompleter) (map[string]*EvaluateResult, error)` carry no IDs, no action/assertion split, no outcome and no structured observations.
- Outcomes, `decide:` polling, terminal `then:` steps, manual steps and script claims all cut across that split.
- Adding them to both interfaces would touch every one of the 32 step and test types for semantics most of them never use.
- The controller's single `Run()` already carries resume, cleanup modes, until, pause and iterations. Making it also evaluate outcomes is where regressions would come from.

**Why not refactor the engine first:**

- The controller works and is well covered (83%).
- A refactor up front delays the first runnable procedure by the whole refactor, which conflicts with "start testing tomorrow".
- It risks the infrastructure behaviour (resume, cleanup, adoption) that took the last several releases to get right.
- The plan says to avoid a rewrite until one is shown to be required. Nothing so far shows that.

**Why this option:**

- **The first procedure runs within days.** A local node needs no environment file, so CLI and HTTP procedures can run before any infrastructure work.
- **Reuse is real, not nominal.** Actions call `ifaces.Node.Execute`; assertions wrap `internal/eval`; captured files go through `internal/capture` and `internal/artifacts`.
- **Legacy users see no change** until the adapter exists, and the adapter can be validated by running the same examples through both engines and comparing results.
- **The environment layer is the one shared seam.** Moving platform and node lifecycle out of the controller into an `internal/environment` package is the only refactor of existing code. It is scoped to one PR and guarded by the controller's existing tests.

**Cost:**

- For a while there are two engines. That is acceptable on `next`, and is the point of the adapter step.
- The adapter must reach parity with legacy semantics that are themselves inconsistent (section 2.2). Where they differ, the adapter reproduces legacy behaviour, and the differences are documented rather than fixed silently.

## 7. Proof-of-concept target (section 20)

**Recommended: a small fixture application in this repository**, at `examples/fixture-app/`, with Aether Ops as the second target once Phase 2's browser driver exists.

**The fixture application:**

- One Go binary with no CGO and no new heavy dependencies. Server-rendered HTML is embedded.
- Pages: login (a fixed fixture user, with one disabled user), a list of "deployments", and a create form.
- A REST API: `GET /api/health`, `GET /api/deployments`, `POST /api/deployments`. Writes need a token.
- Persistence to a JSON file through write-then-rename, so persistence can be verified independently by reading the file on the node or by restarting the process.
- **Deterministic switches for negative outcomes and waits:**
  - a quota (`--max-deployments`) gives a `quota-exceeded` outcome;
  - a startup delay (`--ready-after 5s`) gives a script step something real to wait for;
  - fixed fixture data and a fixed clock option keep screenshots reproducible.
- **Runs** on a local node (so Phase 1 needs no infrastructure) and in an LXD container (to exercise providers, artifact capture from a remote target, and cleanup).

**Why not Aether Ops first:**

- It is large, and its UI and API are moving.
- It needs real infrastructure to come up.
- Failures in it would be hard to tell apart from DART defects while the engine is being built.
- The fixture app can grow a case for every acceptance criterion in 20.2, including a deliberately broken assertion and an `unclassified` run, and can live in CI.

**What Phase 1 covers of 20.1:**

| 20.1 step | Phase 1 coverage |
| --- | --- |
| 1, 2: provision and health | Yes. |
| 3, 4, 6: browser login, create, visible | Phase 2; Phase 1 does them through the API. |
| 5: screenshots | Phase 2. |
| 7: API verification | Yes. |
| 8: independent persistence | Yes, by reading the file on the node. |
| 9: portable record | Yes. |
| 10: Markdown guide | Phase 3. |
| 11: negative outcome with `then:` | Yes. |
| 12: script wait | Yes. |
| 13: cleanup | Yes. |

## 8. Migration risks

| Risk | Likelihood | Impact | Mitigation |
| --- | --- | --- | --- |
| Commands can't be cancelled; a hung script or `decide:` poll leaves processes on targets. | High | Medium | Context plumbing and a kill path per provider (4.1). Where a provider has no kill path yet, report the timeout as an error and document it as "not killed". |
| No CI for Go tests: regressions on `next` go unnoticed. | High | High | Phase 1 PR 1 adds `go vet` and `go test -race` on PRs to `next` and `main`. |
| Two engines drift; legacy behaviour changes by accident. | Medium | High | The controller stays untouched except for the environment extraction. Parity tests run the same examples through both engines once the adapter lands. |
| `{{env.*}}` means two things (C2). | High | Medium | Decide now (9.2). `dart validate` names the namespace in errors. |
| Secrets leak into events, results or terminal output. | Medium | High | `secret.*` values are registered with a redactor at resolution time, applied to every event, result and artifact the engine writes. A test asserts that a known secret never appears in the run directory. |
| The environment extraction breaks resume, cleanup or adoption. | Medium | High | One scoped PR. The controller's resume, cleanup and adoption tests must pass unchanged, plus a live LXD run of `lxd-checkpoint.yaml` before merge. |
| Script steps assume local paths, but `run:` executes on the target. | Medium | Medium | The engine pushes the script to the target (existing file transfer), runs it, then removes it. This is documented with the contract. |
| Schema churn after people write procedures. | Medium | Medium | Procedures carry `version: 1`; `dart validate` rejects unknown keys (unlike legacy). Changes before promotion to `main` are allowed but noted in the plan's revision notes. |
| Scope creep from Phases 2–3 into Phase 1. | Medium | Medium | The Phase 1 PR list (section 10) is the boundary. The browser, documentation and catalog work wait. |
| Pre-existing defects (section 5) undermine the proof of concept on remote LXD. | Low for the PoC (local LXD) | Medium | Fix them on `main` separately and merge `main` into `next` (9.7). |

## 9. Decisions for Ben

1. **16.7 approach** (section 6): a new engine on a common representation, beside the unchanged controller, with an adapter later in Phase 1. *Recommended.*
2. **What `{{env.*}}` means in procedures (C2).**
   - Option (a): follow the plan, so `env.*` is the environment definition in procedures, while legacy keeps the process environment.
   - Option (b): use a different namespace for procedures.
   - *Recommended:* (a), as the plan's examples are written, with process variables available in procedures as `{{os.X}}`.
3. **Artifact directory variable (C1).**
   - *Recommended:* export `DART_ARTIFACTS_DIR`, the shipped name, and also export the plan's `DART_ARTIFACT_DIR` for script steps, so both work.
   - The alternative is to amend the plan to say `DART_ARTIFACTS_DIR`.
4. **CLI shape.** *Recommended:* add subcommands (`validate`, `run`, `test`) alongside the existing flag-only invocation, which stays exactly as it is.
5. **Exit codes for the new subcommands.** *Recommended:*
   - 0 passed
   - 1 failed
   - 2 usage or definition error
   - 3 `unclassified`
   - 4 `incomplete`
   - 5 infrastructure or action error

   The legacy invocation keeps 0/1/2.
6. **Secrets source for Phase 1.** *Recommended:* `{{secret.name}}` resolves from the environment variable `DART_SECRET_<NAME>`, or from a file given by `--secrets <file>` (YAML, kept out of the repository). Secret providers such as Vault are deferred (21.2, "Safety").
7. **Pre-existing defects** (section 5, end). *Recommended:* fix them as small PRs on `main`, then merge `main` into `next`. They affect current users and are independent of this work.
8. **Proof-of-concept target** (section 7): the in-repo fixture app first, Aether Ops after Phase 2. *Recommended.*

## 10. Phase 1 as ordered, reviewable PRs

Each PR goes from a `phase-1/<topic>` branch into `next`, with tests and docs. PRs 1–3 make a procedure runnable; each later PR adds one plan capability.

| # | Branch | Contents | Done when |
| --- | --- | --- | --- |
| 1 | `phase-1/ci` | A GitHub workflow running `go vet ./...`, `go test -race ./...` and `dart --check` on every suite example, on PRs to `next` and `main`. A `make test` target. | CI is green on `next`. |
| 2 | `phase-1/procedure-schema` | `internal/procedure`: types and strict parsing for `kind: procedure` and `kind: suite`, `version: 1`. Covers IDs, typed inputs with defaults and examples, steps (`action`, `assert`, `capture`, `documentation`, `outputs`), `outcomes`, `decide` (list and map forms), `manual`, `script` with required safety flags, and `defaults.decide_timeout`. Static validation per 14 and 21.3: unique IDs, references, exactly one default outcome, `decide:` naming defined outcomes, answers mapping only to listed outcomes, missing safety flags, cycles. Published JSON Schema at `docs/schema/procedure-v1.json`, checked against the parser in tests. `dart validate <path>`. No execution. | `dart validate` accepts the plan's 8.2, 8.3 and 8.5 examples and rejects a table of broken ones with line numbers. |
| 3 | `phase-1/engine-core` | `internal/engine`: the IR, the action and assertion registries, and the sequential executor with `context.Context`. Resolver for `input.*`, `env.*`, `secret.*` and `steps.<id>.outputs.*`, with secret redaction. First actions: `cli.exec` (on a target node; a local node is implicit) and `http.request`. First assertions: CLI evaluators wrapped from `internal/eval`, `http.status`, `json.contains`, `json.not_contains`, `output.equals`. Step `outputs:` by JSONPath. Result model (step, assertion and run status). `dart run <procedure> --input k=v`. | A CLI-plus-HTTP procedure runs on the local node with pass/fail per assertion and redacted secrets. **Ben can start testing here.** |
| 4 | `phase-1/run-record` | `events.jsonl` (the plan's event schema), `results.json`, and `manifest.json` v2 with provenance (10.1: run ID, DART version and commit, git state of the procedure directory, resolved inputs with secrets redacted, timings). JUnit rendered from `results.json`. Atomic writes; written on abort. | A run directory is self-contained and a test proves no secret appears in it. |
| 5 | `phase-1/outcomes` | `decide:` polling of the step's own assertions and the outcomes' assertions together. Terminal outcomes with `then:`; default-outcome assertions as the final check; `unclassified`; outcome plus status (21.3); a two-way match is reported as a definition error. Suites: `cases` with `expect.outcome`, and `dart test`. The exit codes from 9.5. | Plan 8.3 and 8.5 semantics are covered by table tests, including an `unclassified` run and a failing `then:`. |
| 6 | `phase-1/script-run` | `script.run`: push the script to the target, JSON input via a temporary file on stdin, a JSON result on stdout, stderr to the log, artifacts via the existing capture code, timeout with kill where the provider supports it, outcome claims checked against `decide:` and the outcome's assertions (21.3), and the required safety flags. Retries are allowed only when `idempotent: true`. | A script step on local and on an LXD container returns outputs asserted in YAML, and an unlisted outcome claim is an error. |
| 7 | `phase-1/manual-steps` | `manual:` with instructions, confirm, evidence (file paths become artifacts), timeout, answers mapped to outcomes, and the `mutates` / `destructive` flags. Interactive (TTY) prompting; `blocked` / `incomplete` when non-interactive. The confirmation record (who, when, answer, evidence, and whether a person or an agent confirmed); agent confirmation refused unless a runtime policy flag allows it. | A non-interactive run ends `incomplete` with exit code 4, and an interactive run records the confirmation. |
| 8 | `phase-1/environment` | Extract platform and node lifecycle from the controller into `internal/environment` (no behaviour change for legacy). `kind: environment` files reuse the existing `nodes`, `docker` and `lxd` blocks verbatim. Targets in procedures name nodes. `--env <file>` for `run` and `test`; cleanup modes apply. | The controller's tests pass unchanged, a live `lxd-checkpoint.yaml` run is unchanged, and a procedure runs against an LXD container. |
| 9 | `phase-1/fixture-poc` | The fixture app (section 7) plus procedures and a suite covering 20.1 steps 1–2, 7–9 and 11–13, on a local node and on LXD. CI runs the local variant. | The Phase 1 subset of 20.2 holds on a real run. |

**Legacy adapter:** the plan's Phase 1 bullets "support existing CLI execution through the new procedure representation" and "preserve or adapt existing suite execution" are met in two parts:

- **Preservation:** legacy suites run unchanged on the current controller throughout Phase 1.
- **Adaptation:** a tenth PR, `phase-1/legacy-adapter`, translates legacy `execute` steps and tests, with their evaluators, into the IR behind `dart test --engine next <legacy suite>`. A parity test runs `examples/basic` and `examples/file-operations` through both engines. Full parity (every step and test type) is Phase 2 work. That PR can come before or after PR 9; it depends only on PRs 3–5.

**Ordering notes:**

- PRs 2 and 3 can be reviewed in parallel once the schema types are agreed.
- PR 8 is the only one that touches existing code paths and should get the most careful review.
- PRs 6 and 7 are independent of each other.
