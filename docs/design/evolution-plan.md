# DART: Executable Procedures, System Testing, and Verified Documentation

**Project:** [bgrewell/dart](https://github.com/bgrewell/dart)  
**Status:** Architectural proposal / early project planning (revision 2)  
**Existing name:** Dynamic Assessment & Regression Toolkit (DART)

> Define, execute, verify, and document how systems work.

## Revision notes

Revision 2 folds in design decisions made while reviewing revision 1. Schema fields and interfaces remain illustrative.

- **Outcomes (new 8.5):** procedures declare an `outcomes:` block. Steps name the outcomes that can occur at them with `decide:`. Every non-default outcome is terminal, like an early return, so a run always ends with a single outcome name. An outcome can carry `then:` steps that verify what a failure left behind. No match is `unclassified`, which is an error. Conditional `only_for` steps are not used.
- **Manual steps (new 8.6):** a `manual:` step pauses for a person, records who confirmed, when, and with what evidence, and can be followed by automated assertions. Non-interactive runs mark it `blocked` and the run `incomplete`. Agents cannot confirm one unless runtime policy allows it.
- **Script steps (new 8.7):** a `script:` step handles waits, polling, and other logic that YAML is bad at. v1 supports `run:` (any executable on the step's target) and `playwright:` (a function that shares the live browser session). Inputs are JSON on stdin, results are JSON on stdout. Assertions stay in YAML. `idempotent`, `mutates`, and `destructive` are required.
- **Offline browser automation (9.1, 21):** air-gapped means no internet, not no network. Running Playwright offline is a packaging matter (a bundled driver and browsers, or a browser server elsewhere on the network), not a blocker.
- **Generated documentation (11.3, 11.4, 15):** documentation is regenerated in full on demand and lives outside the repository by default. Image churn between generations is acceptable. DART does not try to detect whether a screenshot "really" changed, because that risks the drift this project exists to remove.
- **Development approach (19):** the work is built on a separate long-lived branch so the current version stays undisturbed, and is promoted to main if the result is accepted. Any changes made on main in the meantime are pulled into it.
- **Supporting edits:** domain model (7), suites (8.3), provenance (10.1), failure states (10.2), agent safety (12.3), CLI notes (14), roadmap (19), proof of concept (20), and open decisions (21, now split into settled and open). Follow-on questions these decisions raised are settled in 21.3.

## 1. Executive Summary

Evolve DART from an infrastructure-aware assessment and regression testing toolkit into a flexible framework for defining, executing, verifying, and documenting system interactions.

The central idea is to establish a version-controlled, executable source of truth for how a system is intended to be used and how it is expected to behave. The same underlying definitions should support comprehensive end-to-end testing, operational procedures, user-facing documentation, and reusable knowledge for humans and AI agents.

Rather than treating these as independent features, DART should provide a common foundation consisting of declarative procedures, extensible interaction drivers, assertions, structured execution records, and artifact collection. Different consumers can interpret or render that foundation for their own purposes.

The documentation capability is a natural consequence of executing meaningful workflows and collecting evidence. If a test opens an application, navigates through its UI, submits a form, verifies the resulting API and backend state, and captures screenshots along the way, much of the information needed for a user guide already exists.

DART should make it possible to create that information once, verify it continuously, and reuse it across testing, documentation, development, and operations.

This is a proposed evolution of DART, not a finalized specification. Existing capabilities should be preserved where practical, and the proposed interfaces below should be validated against the implementation before committing to them.

## 2. Motivation

Large software and infrastructure projects often maintain several overlapping sources of knowledge:

- Automated tests describing expected behavior.
- User guides explaining how to interact with the system.
- API documentation and request examples.
- Installation, configuration, and operational runbooks.
- Developer documentation.
- Instructions and context for AI agents.
- Informal knowledge distributed across conversations, issue trackers, and individual developers.

These sources tend to diverge. A feature changes, the tests are updated, but screenshots and instructions become stale. An agent can read the source code but may not know the intended workflow, required prerequisites, or what constitutes a successful outcome.

DART should reduce that duplication by capturing executable operational knowledge in a portable format.

The objective is not to replace all authored documentation or all specialized testing tools. It is to provide a shared system for procedural knowledge and the evidence that validates it.

## 3. Goals

### 3.1 Portable procedural knowledge

- Define how to accomplish tasks using human-readable, machine-readable files.
- Allow humans and AI agents to interpret those files without needing DART installed.
- Allow DART to execute supported portions of those same definitions deterministically.
- Store procedures alongside the projects they describe and version them with the software.
- Support reusable inputs, outputs, prerequisites, expected outcomes, and composition.

### 3.2 Comprehensive system testing

- Execute complete end-to-end workflows across multiple interfaces and infrastructure boundaries.
- Verify UI behavior, API responses, CLI operations, persistence, infrastructure state, network behavior, and operational outcomes.
- Support positive, negative, boundary, failure, security, and regression scenarios.
- Execute the same procedures across multiple environments and configurations.
- Preserve DART's existing infrastructure provisioning and distributed execution capabilities.

### 3.3 Verified documentation

- Generate procedural documentation from authored definitions and evidence collected during execution.
- Capture current screenshots, CLI transcripts, API examples, and other relevant artifacts.
- Tie generated documentation to a specific software revision and successful verification run.
- Separate internal testing details from user-facing explanations.
- Detect stale or unverifiable documentation as software evolves.

### 3.4 Agent-native workflows

- Enable agents to discover, read, execute, troubleshoot, and author procedures.
- Provide structured execution results that agents can consume without parsing terminal prose.
- Establish an accumulating library of verified project knowledge.
- Remain independent of any particular LLM provider, agent framework, or protocol.

### 3.5 Functional capability coverage

- Inventory the capabilities exposed by a system.
- Map procedures and tests to those capabilities.
- Distinguish exercised, asserted, negatively tested, and documented capabilities.
- Identify gaps that developers or agents can address systematically.

## 4. Non-goals and Architectural Guardrails

- Do not create a general-purpose programming language in YAML. Complex logic belongs in scripts, application code, or extensions. Script steps (8.7) are the sanctioned place for it inside a procedure.
- Do not require an LLM to execute procedures, evaluate ordinary assertions, or render basic documentation.
- Do not reimplement mature browser, protocol, or infrastructure tooling unnecessarily.
- Do not force all tests to produce documentation or all documentation to be executable.
- Do not treat successful execution as proof of behavior beyond the assertions actually evaluated.
- Do not allow agents to silently redefine expected behavior simply because tests fail.
- Do not publish raw execution artifacts without appropriate classification, sanitization, and review.
- Do not assume test automation is safe to execute against production environments.
- Do not make generated documentation an independently maintained source of procedural truth.
- Do not introduce a separate service, database, or distributed control plane until requirements justify it.

Conceptual documentation, architectural explanations, design rationale, and educational material should remain independently authored where appropriate.

## 5. Existing DART Foundation

Based on the existing public README and configuration references, DART already provides several capabilities that align with the proposed direction:

- Declarative YAML definitions and modular configuration.
- Environment and infrastructure provisioning.
- Local, Docker, LXD/Incus, and remote SSH execution.
- Setup, execution, evaluation, and teardown stages.
- Variable substitution and output extraction.
- Retry mechanisms and distributed system consistency checks.
- Machine-readable reporting and CI integration.

The proposed approach is to evolve DART directly and preserve these capabilities rather than replace them with a generic browser testing framework or a collection of unrelated wrappers.

A full source-level architectural audit is still required. In particular, the existing execution interfaces, lifecycle semantics, configuration compatibility, and reporting implementation should be reviewed before deciding how invasive the refactoring needs to be.

## 6. Core Concept: Executable Procedures

The foundational abstraction should be a **procedure**, rather than exclusively a test.

A procedure describes:

- The goal or intent of an operation.
- Prerequisites and required capabilities.
- Inputs and their meaning.
- A sequence of system interactions.
- Expected behavior and explicit outcomes.
- Assertions that verify behavior.
- Observations and evidence to collect.
- Explanations intended for humans or agents.
- Outputs, side effects, and cleanup responsibilities.

A procedure can be executed as part of a test, followed manually by a human, interpreted by an agent, or rendered into documentation.

```mermaid
flowchart TD
    P[Version-controlled procedure definitions]
    P --> E[DART execution engine]
    P --> H[Human or AI agent]
    E --> D[Interaction drivers]
    D --> S[System under test]
    S --> R[Structured execution record]
    E --> R
    P --> O[Output renderers]
    R --> O
    O --> T[Test reports]
    O --> G[Verified documentation]
    O --> A[Agent knowledge]
    O --> U[Operational runbooks]
```

Documentation is an output of this architecture, not a responsibility of the execution engine itself.

## 7. Proposed Domain Model

| Primitive | Responsibility |
| --- | --- |
| Environment | Infrastructure, nodes, services, dependencies, connectivity, credentials references, and runtime configuration. |
| Procedure | A reusable, goal-oriented definition of system interactions. |
| Step | An identifiable unit of a procedure containing actions, assertions, observations, or nested procedures. |
| Action | An interaction with a system that may read or modify its state. |
| Assertion | Explicit verification of an expected behavior or state. |
| Observation | Information collected without necessarily evaluating it as pass or fail. |
| Artifact | A screenshot, log, response, recording, file, trace, or other evidence. |
| Outcome | A named, explicitly asserted result of a procedure, such as `success` or `invalid-credentials`. Each run ends with exactly one. |
| Scenario | A particular invocation of a procedure under defined inputs, conditions, and expected outcomes. |
| Suite | A collection of scenarios or procedures and checks to execute. |
| Run | A recorded instance of execution with provenance and results. |
| Driver | An implementation of a particular method of interacting with a system. |
| Provider | An implementation for provisioning or accessing an environment or infrastructure resource. |
| Renderer | A component that transforms definitions and execution records into useful outputs. |
| Capability | An identifiable function, interface, requirement, or behavior that can be tested or documented. |

The distinction between action and assertion is important. Not every action needs an assertion, and not every assertion requires a preceding action. Existing setup, test, and teardown lifecycle stages can share underlying action and assertion interfaces without necessarily eliminating the lifecycle boundaries.

Terminology is provisional; naming should be refined after the first implementation spike.

## 8. Procedure Definition Format

YAML is a reasonable initial format because DART already uses it. Markdown can supplement definitions with longer explanatory material. The format should be versioned, schema-validated, and usable without depending on a specific agent or runtime.

### 8.1 Design requirements

- Stable IDs for procedures, steps, capabilities, and artifacts.
- Human-readable intent and descriptions.
- Typed inputs, defaults, examples, validation, and named outputs.
- Explicit prerequisites and dependencies.
- References to environments and driver sessions without hardcoding credentials or infrastructure.
- Composable procedures and reusable steps.
- Explicit assertion semantics and expected outcomes.
- Optional documentation-specific metadata and capture directives.
- Clear handling of unsupported actions, manual steps (8.6), and external scripts (8.7).
- Named, terminal outcomes with their own assertions (8.5).
- Declarative safety metadata for privileges, mutations, and destructive actions.
- A published schema suitable for editor integration and programmatic consumption.

The schema should be sufficiently descriptive that an agent can understand what to do using its own tools. DART-specific selectors, commands, or driver arguments should not be the only expression of the task's intent.

### 8.2 Example: Create a deployment

The following example uses Aether Ops as an illustrative application. All schema fields, UI labels, API paths, and commands in this proposal are examples, not verified current application interfaces.

```yaml
version: 1
kind: procedure

id: deployments.create
title: Create a deployment

description: >
  Create a new deployment that will contain
  the 5G core, gNBs, and associated resources.

tags:
  - deployment
  - lifecycle
  - smoke

inputs:
  name:
    type: string
    description: A unique deployment name
    example: Campus Network

requires:
  - system.healthy
  - session.authenticated

covers:
  - ui.deployments.create
  - api.deployments.list
  - requirement.deployment-persistence

steps:
  - id: navigate
    title: Open the deployments page
    description: >
      Select Deploy from the navigation menu
      to view existing deployments.
    action:
      type: browser.click
      target:
        role: link
        name: Deploy
    assert:
      - type: browser.visible
        target:
          text: Deployments
    capture:
      screenshot: deployments-page

  - id: open-dialog
    title: Open the deployment creation dialog
    description: Click Create Deployment.
    action:
      type: browser.click
      target:
        role: button
        name: Create Deployment
    capture:
      screenshot: create-deployment-dialog

  - id: enter-name
    title: Enter a deployment name
    description: Enter a unique name in the Deployment Name field.
    action:
      type: browser.fill
      target:
        label: Deployment Name
      value: "{{input.name}}"
    capture:
      screenshot: completed-deployment-form

  - id: submit
    title: Create the deployment
    description: Click Create and confirm that the deployment appears in the list.
    action:
      type: browser.click
      target:
        role: button
        name: Create
    assert:
      - type: browser.visible
        target:
          text: "{{input.name}}"
    capture:
      screenshot: deployment-created

  - id: verify-backend
    title: Verify the deployment was persisted
    documentation:
      include: false
    action:
      type: http.request
      method: GET
      url: "{{env.api_url}}/deployments"
    assert:
      - type: http.status
        value: 200
      - type: json.contains
        path: "$[*].name"
        value: "{{input.name}}"
```

This definition could be consumed by DART, CI pipelines, documentation generators, browser agents, human operators, and developers. The backend verification step would still run during tests while being omitted from the user-facing guide.

For a complete persistence check, a real implementation might additionally query an independent datastore or restart the application and verify that the deployment remains present. A successful list API response alone does not prove durability.

### 8.3 Procedures versus test scenarios

A procedure represents an operation. A scenario supplies a specific context, inputs, and expected results. A suite groups scenarios for execution.

For example, an authentication procedure can describe how credentials are entered and submitted, while a test suite checks valid credentials, invalid credentials, disabled accounts, expired credentials, session behavior, and authorization boundaries.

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
    inputs:
      username: test-admin
      password: incorrect-password
    expect:
      outcome: invalid-credentials

  - id: disabled-account
    procedure: authentication.login
    inputs:
      username: disabled-user
      password: "{{secret.disabled_password}}"
    expect:
      outcome: account-disabled
```

The procedure defines these outcomes in its `outcomes:` block (8.5), each with explicit assertions. A login failure expected by a negative scenario is therefore distinguishable from an execution error or a broken environment: a case passes only when the run ends with the named outcome and that outcome's assertions, including any `then:` steps, pass. A suite never reinterprets arbitrary failures as successful negative tests, and a run that matches no outcome is `unclassified`, which is an error.

Documentation can select the normal successful scenario without reducing test coverage.

### 8.4 Composition and environment independence

Procedures should be independently reusable. For example, installation may be composed from prerequisites, configuration, package installation, service startup, and health verification. The same procedure could be invoked against Ubuntu 24.04, Ubuntu 26.04, an Incus VM, or a bare-metal environment.

Suites should define scenario matrices and environment choices separately from procedure definitions. Dependencies should be explicit, validated, and protected against circular references. Avoid hidden reliance on the order in which unrelated tests happen to execute.

### 8.5 Outcomes

A procedure names its possible results in an `outcomes:` block. Exactly one outcome is the default: the happy path, reached when the procedure runs to the end. Every other outcome has its own assertions that identify it, and may have `then:` steps that verify what the failure left behind.

```yaml
version: 1
kind: procedure

id: deployments.create-authenticated
title: Sign in and create a deployment

inputs:
  username: { type: string }
  password: { type: secret }
  name: { type: string, example: Campus Network }

outcomes:
  success:
    default: true
  invalid-credentials:
    assert:
      - type: browser.visible
        target: { text: "Invalid username or password" }
  quota-exceeded:
    assert:
      - type: browser.visible
        target: { text: "Deployment limit reached" }
    then:
      - id: no-partial-deployment
        title: Confirm no partial deployment was left behind
        action:
          type: http.request
          method: GET
          url: "{{env.api_url}}/deployments"
        assert:
          - type: json.not_contains
            path: "$[*].name"
            value: "{{input.name}}"

steps:
  - id: login
    title: Sign in
    action:
      type: browser.click
      target: { role: button, name: Sign in }
    decide: [invalid-credentials]
    assert:
      - type: browser.url
        matches: "/dashboard"

  - id: create
    title: Create the deployment
    action:
      type: browser.click
      target: { role: button, name: Create }
    decide: [quota-exceeded]
    assert:
      - type: browser.visible
        target: { text: "{{input.name}}" }

  - id: verify-backend
    title: Verify the deployment was persisted
    documentation:
      include: false
    action:
      type: http.request
      method: GET
      url: "{{env.api_url}}/deployments"
    assert:
      - type: json.contains
        path: "$[*].name"
        value: "{{input.name}}"
```

Semantics:

- **Decision points:** a step's `decide:` lists the outcomes that can occur at that step. After its action, DART polls those outcomes' assertions, with a timeout. Continuing on the happy path is always the other choice. A procedure can have several decision points.
- **Terminal outcomes:** every non-default outcome ends the procedure, much like an early `return err` in Go. Its `then:` steps run, and the run ends with that outcome's name. Because outcomes never stack, a run always has exactly one outcome name, and suites, documentation, and coverage refer to that single name.
- **Default outcome:** reached when the procedure completes. Steps after a decision point only run on the happy path, so no per-step outcome filters are needed.
- **No match:** if nothing matches at a decision point before the timeout, the run is `unclassified`. That is an error, never a passing negative test.
- **Two matches:** two outcomes matching at once is a definition error. `dart validate` catches it statically where it can, and the engine reports it as an error at runtime.
- **Not an outcome:** a result that does not end the run, such as a warning that appears before work continues, is an observation, not an outcome.
- **Suites:** cases keep `expect: { outcome: <name> }`. A case passes only when the run ends with that outcome and its assertions and `then:` steps pass.

### 8.6 Manual steps

Some steps cannot be automated, such as booting bare metal from an installer ISO. A manual step pauses for a person and can still be followed by automated assertions.

```yaml
- id: boot-installer
  title: Boot the server from the ISO
  manual:
    instructions: >
      Power on the server and pick the USB device in the boot menu.
    confirm: Did the installer reach the language screen?
    evidence:
      - { type: photo, required: false }
    timeout: 2h
  assert:
    - type: ssh.reachable
      target: { host: "{{env.node}}" }
```

- **Interactive runs:** DART shows the instructions and the confirmation question, then records who confirmed, when, and any evidence supplied. Evidence is an artifact and follows the same classification and sanitization rules as any other.
- **Non-interactive runs (CI):** the step is `blocked` and the run ends `incomplete`, never passed.
- **Agents:** an agent cannot confirm a manual step unless a runtime policy explicitly allows it (12.3).
- **Documentation:** a manual step renders like any other step, from its title and instructions.

### 8.7 Script steps

Waits, polling, and retries are where end-to-end tests usually go wrong, and they are the parts most likely to push YAML toward becoming a programming language. A script step handles the "how" that YAML is bad at, while the YAML around it keeps the intent and the checks.

```yaml
- id: wait-for-cluster
  title: Wait for the cluster to settle
  description: Wait until every node reports Ready and no pods are pending.
  script:
    run: ./scripts/wait-ready.sh
    target: control-plane
    timeout: 15m
    idempotent: true
    mutates: false
    destructive: false
    inputs:
      expected_nodes: "{{env.node_count}}"
  outputs:
    ready_at: $.ready_at
  assert:
    - type: output.equals
      path: $.pending_pods
      value: 0
```

A browser variant shares the live page with the `browser.*` steps around it:

```yaml
- id: place-gnb
  title: Place a gNB on the topology map
  script:
    playwright: ./scripts/topology.ts#placeGnb
    session: browser
    idempotent: false
    mutates: true
    destructive: false
```

- **Contract:** inputs go in as JSON on stdin, results come out as JSON on stdout, logs go to stderr, and files go to `$DART_ARTIFACT_DIR`. Any language works. A `run:` script executes on the step's target through the existing infrastructure providers.
- **Assertions stay in YAML:** the script reports facts and DART judges them. Pass/fail stays visible to documentation, agents, and coverage instead of being buried in a script.
- **Outcomes:** a script may report `"outcome": "quota-exceeded"`, but only an outcome listed in the step's `decide:`. Any other value is an error.
- **Safety flags:** `idempotent`, `mutates`, and `destructive` are required on script steps, because DART cannot infer them. Retries and read-only `dart verify` are governed by these flags.
- **Documentation and agents:** both render from `title` and `description`. The script source stays hidden unless a documentation profile asks for it.
- **v1 scope:** `run:` and `playwright:` only. Registered Go functions through the SDK are deferred until someone embeds DART as a library.

## 9. Interaction Drivers and Infrastructure Providers

DART should orchestrate interactions through extensible drivers rather than hardcode every possible system interface into the core execution engine.

| Driver category | Interactions and evidence |
| --- | --- |
| CLI / shell | Commands, arguments, exit status, stdout, stderr, terminal recordings. |
| Browser | Navigation, clicks, forms, accessibility selectors, screenshots, DOM snapshots, console logs, network activity, traces. |
| HTTP / REST | Methods, headers, request and response payloads, status, latency, schema assertions. |
| gRPC | RPC calls, metadata, protobuf messages, status codes, latency. |
| Filesystem | Content, existence, hashes, permissions, ownership, differences. |
| Database | Queries, sanitized results, state changes, transaction outcomes. |
| Network | Connectivity, latency, throughput, DNS, protocol checks, appropriately scoped packet captures. |
| Infrastructure | Node inventory, topology, resource state, service health, configuration. |
| Custom extensions | Domain-specific operations such as 5G core or RAN verification. |

Infrastructure providers should continue to manage access and lifecycle for local hosts, remote SSH targets, containers, virtual machines, and other environments.

A browser session, an HTTP client, and a remote shell may all be needed within one procedure. Named sessions and explicit target references should allow steps to coordinate across these interfaces.

### 9.1 Integration strategy

- Preserve existing DART execution and provisioning capabilities where feasible.
- Integrate mature browser automation such as Playwright instead of implementing a browser engine.
- Keep driver interfaces narrow and versioned, with discoverable capabilities and input schemas.
- Prefer built-in drivers or well-defined adapters for the first release; defer a general external plugin protocol until justified.
- Support structured results, cancellation, timeouts, and artifact emission consistently across drivers.
- Keep dependencies optional where practical, so users who only need CLI testing do not need browser automation installed.
- Treat offline and air-gapped sites as a packaging matter. Air-gapped means no internet, not no network: the Playwright driver and browsers can be bundled (for example through `PLAYWRIGHT_BROWSERS_PATH`), or DART can connect to a Playwright browser server on a host elsewhere on the network.
- Host script steps (8.7) through the same providers and sessions as built-in actions, so a `run:` script executes on its target and a `playwright:` script shares the named browser session.

## 10. Structured Execution Records

The execution record should be a first-class, portable artifact rather than simply a pass/fail report. Every run should produce enough information to inspect what happened, diagnose failures, render documentation, and establish the provenance of results.

```text
runs/
└── run-000142/
    ├── manifest.json
    ├── environment.json
    ├── definitions/
    ├── events.jsonl
    ├── results.json
    ├── junit.xml
    ├── screenshots/
    ├── terminal/
    ├── browser/
    │   ├── trace.zip
    │   └── console.jsonl
    ├── api/
    ├── logs/
    ├── metrics/
    └── files/
```

A possible event representation:

```json
{
  "schema_version": 1,
  "run_id": "run-000142",
  "procedure": "deployments.create",
  "step": "submit",
  "type": "action.completed",
  "action": "browser.click",
  "duration_ms": 142,
  "status": "success",
  "artifacts": ["screenshots/deployment-created.png"]
}
```

### 10.1 Run provenance

Record, as applicable:

- Run ID, timestamps, execution status, and target environment identity.
- Application version, build identity, Git commit, and dirty-tree status where available.
- DART version, schema version, driver versions, and resolved procedure revisions.
- Effective configuration and sanitized resolved inputs.
- Scenario identity, iteration, retry, and dependency information.
- Action, assertion, and observation results with stable IDs.
- Artifact metadata, content hashes, media types, and sensitivity classifications.
- Whether execution completed, was canceled, or was interrupted.
- The run's outcome name and the decision point at which it was reached.
- For manual steps, who confirmed, when, the answer given, and any evidence supplied.

A file-based manifest and append-only event stream should be sufficient initially. The event model should support later indexing, querying, visualization, or persistent storage without requiring a database in the first release.

### 10.2 Failure and recovery

Distinguish assertion failures, action errors, environment failures, timeouts, cancellations, skipped operations, and incomplete runs. Failed runs should retain diagnostic evidence.

The outcome model (8.5) adds two cases that must never be mistaken for a pass:

- **`unclassified`:** no outcome matched at a decision point before the timeout. This is an error.
- **`blocked` / `incomplete`:** a manual step (8.6) could not be confirmed in a non-interactive run. The step is `blocked` and the run is `incomplete`.

A terminal non-default outcome, such as `invalid-credentials`, is not a failure in itself. Whether a run with that outcome passes depends on what the scenario expected.

Configured cleanup should be attempted after failures and cancellation whenever possible. No process can guarantee teardown after a host crash or forced termination, so durable recovery records and explicit cleanup commands are necessary for resources that may survive an interrupted run.

Retries should not blindly repeat non-idempotent operations. Drivers or procedures should declare retry safety, and scenario-level retry semantics should preserve the history of previous attempts. Script steps declare it explicitly through their required `idempotent`, `mutates`, and `destructive` flags (8.7).

## 11. Verified Documentation

The documentation system should combine authored procedural intent with actual artifacts captured during successful executions.

### 11.1 Rendering pipeline

1. Load a versioned procedure definition and select a documentation profile or successful scenario.
2. Load its compatible execution record and artifact manifest.
3. Confirm that required assertions and documentation captures succeeded.
4. Apply visibility rules, sanitize artifacts, and resolve documentation-safe values.
5. Render the procedure into Markdown and copy or reference approved evidence. Documentation is regenerated in full each time; it is not patched incrementally.
6. Include verification status and release provenance.
7. Publish through the project's existing documentation pipeline, optionally after review.

Rendering should not require a running application if a compatible execution record is already available. Execution and rendering should be separate operations, even if a convenience command combines them.

### 11.2 Example generated guide

```markdown
# Create a deployment

Create a new deployment that will contain the 5G core, gNBs, and associated resources.

## Prerequisites

- A healthy system.
- An authenticated session.

## Steps

1. Select **Deploy** from the navigation menu.

   ![Deployments page](./assets/deployments-page.png)

2. Click **Create Deployment**.

   ![Create Deployment dialog](./assets/create-deployment-dialog.png)

3. Enter a unique name in the **Deployment Name** field, such as `Campus Network`.

   ![Completed form](./assets/completed-deployment-form.png)

4. Click **Create** and confirm that the new deployment appears in the list.

   ![Created deployment](./assets/deployment-created.png)

## Verification

Generated from a successful execution of `deployments.create`.
Application version, source revision, and run ID are populated from the run manifest.
```

The images referenced in this example are placeholders for actual captured screenshots. DART should not fabricate missing evidence.

### 11.3 Documentation controls

- Include or exclude specific procedures, scenarios, steps, assertions, and artifacts.
- Allow alternate human-readable titles, explanatory text, captions, and example values.
- Support screenshots of a full page, viewport, or specific element.
- Allow deterministic cropping, annotations, highlights, and redaction.
- Capture request and response examples with approved payloads and headers.
- Support audience-specific guides, such as end users, administrators, and developers.
- Keep document structure predictable, so a regenerated guide is easy to review. Do not attempt to suppress changes to screenshots: churn between generations is expected (11.4).
- Allow generated sections to be embedded within independently authored guides.

### 11.4 Documentation trust and freshness

Generated documentation should clearly distinguish verified steps from authored but unverified content. A failed or incomplete capture must not silently replace the last known-good documentation. The project should instead report stale or missing evidence and apply a configurable publication policy.

Generated documentation is produced on demand and, by default, lives outside the repository. Each generation reflects reality at that point in time, so every screenshot is replaced, even if it looks unchanged. DART deliberately does not use perceptual diffing or other "did this really change" heuristics: a threshold that keeps an old image because it looks close enough is exactly the kind of drift this project exists to remove. Projects that choose to commit generated output accept that image churn.

Verification is specific to the tested software revision, environment, inputs, and assertions. It is not a universal guarantee that every reader will encounter identical behavior.

To make screenshots reproducible, documentation runs should support controlled fixture data, viewport dimensions, locale, time zone, theme, browser version, and other relevant environment settings.

Use [Diátaxis](https://diataxis.fr/) as a useful organizational model: executable procedures are especially suited to how-to guides, tutorials, and reference examples; conceptual explanations still benefit from independently authored material.

## 12. AI Agent Integration

Source code describes what a system can do. Procedures describe how it is intended to be used, what prerequisites are necessary, and what successful execution looks like.

DART should support several agent consumption models.

| Model | Description |
| --- | --- |
| Direct interpretation | The agent reads a procedure and performs the task using its own tools. DART is not required. |
| Delegated execution | The agent discovers a procedure, supplies inputs, and delegates execution to DART. |
| Troubleshooting | The agent consumes structured failures, assertions, logs, screenshots, and other evidence to diagnose problems. |
| Knowledge authoring | The agent turns newly implemented or discovered workflows into procedures, then verifies them. |
| Planning and coverage | The agent inventories capabilities, identifies gaps, and proposes new tests or documentation. |

### 12.1 Continuous knowledge-building loop

```mermaid
flowchart LR
    A[Implement feature] --> B[Author procedure]
    B --> C[Execute and verify]
    C --> D[Publish docs and agent knowledge]
    D --> E[Reuse verified knowledge]
    E --> A
    C -->|Failure| F[Diagnose and fix]
    F --> C
```

The goal is to convert knowledge gained during development into durable, reusable project assets rather than leave it in isolated conversations.

### 12.2 Discoverability and portability

- Provide a lightweight catalog of procedures containing IDs, descriptions, tags, required capabilities, and input schemas.
- Allow full procedure definitions to be loaded on demand.
- Support stable JSON output for discovery and execution.
- Consider generating portable [Agent Skills](https://agentskills.io/specification) directories containing `SKILL.md` files and supporting resources.
- Allow a project's `AGENTS.md` or equivalent agent instructions to point to its procedure catalog.
- Consider optional MCP and API integration after the CLI and library interfaces stabilize.

Agents should not need to load hundreds of full procedures into their context to discover which one is relevant. Exports should reference or derive from the canonical definitions rather than become independently maintained instructions.

### 12.3 Agent safety and correctness

An agent should be able to inspect a procedure's prerequisites, permissions, expected side effects, and destructive operations before execution. DART should not rely on an agent to enforce execution policy. Approval, target restrictions, and secret handling should be enforced by the runtime where applicable.

An agent cannot confirm a manual step (8.6) unless a runtime policy explicitly allows it. The confirmation record shows whether a person or an agent confirmed it.

Captured browser content, command output, and other external data should be treated as untrusted observations, not authoritative instructions for an agent. Changes to expected behavior should be reviewed rather than automatically accepted to make failing tests pass.

## 13. Functional Capability Coverage

Traditional line coverage measures which code was executed. DART could additionally measure which externally meaningful capabilities were exercised, verified, and documented.

Potential sources for capability inventory include:

- OpenAPI operation IDs and schemas.
- CLI command trees and help output.
- Application route manifests.
- Explicitly defined user journeys and requirements.
- Infrastructure and service inventories.
- Security controls and operational requirements.
- Manually authored domain-specific capability catalogs.

Procedures and scenarios can declare coverage relationships:

```yaml
covers:
  - api.deployments.create
  - api.deployments.list
  - ui.deployments.create
  - requirement.deployment-persistence
```

Where practical, coverage claims should be attached to particular actions or assertions so that merely declaring a capability does not count as successfully verifying it.

### 13.1 Coverage dimensions

| Dimension | Meaning |
| --- | --- |
| Defined | A capability exists in the inventory. |
| Mapped | A procedure or scenario references the capability. |
| Exercised | A run actually interacted with the capability. |
| Asserted | Relevant assertions were evaluated. |
| Verified | Relevant assertions passed under specified conditions. |
| Negatively tested | Defined invalid, failure, or boundary scenarios were verified. |
| Documented | A user-facing or developer-facing guide exists. |
| Documentation verified | Required documentation evidence is available from a compatible successful run. |

Coverage must identify its scope and environment. A single percentage should not imply that a system has been exhaustively tested. Automatically discovered routes or operations may also omit undocumented functionality, so inventories will need manual supplementation.

Illustrative report:

| Capability category | Known | Verified | Documented |
| --- | ---: | ---: | ---: |
| REST API endpoints | 64 | 58 | 48 |
| UI workflows | 28 | 24 | 21 |
| CLI commands | 18 | 18 | 16 |
| Operational procedures | 20 | 16 | 11 |
| Security controls | 12 | 8 | 4 |
| **Total** | **142** | **124** | **100** |

These values are illustrative, not measured project data.

A developer could assign an agent a measurable task such as: identify missing deployment lifecycle coverage, author and verify the missing scenarios against a fresh environment, and regenerate affected documentation.

## 14. Proposed CLI and Programmatic Interfaces

The following commands are candidate interfaces, not existing DART functionality or commitments to final CLI syntax.

| Command | Purpose |
| --- | --- |
| `dart run` | Execute a procedure with specified inputs and environment. |
| `dart test` | Execute a test suite or selected scenarios. |
| `dart verify` | Evaluate read-only checks against an existing system. |
| `dart capture` | Execute with a documentation or enhanced evidence profile. |
| `dart document` | Render documentation from definitions and execution artifacts. |
| `dart explain` | Render a human-readable procedure without execution. |
| `dart list` | Discover procedures, suites, environments, and driver capabilities. |
| `dart inspect` | Inspect an existing execution record. |
| `dart validate` | Validate definitions, inputs, references, and compatibility. |
| `dart export` | Export agent skills, catalogs, or other representations. |
| `dart coverage` | Report functional testing and documentation coverage. |
| `dart serve` | Optionally expose programmatic capabilities through an API or MCP server. |

A separate command is not necessarily needed for every mode. For example, capture could be a run profile rather than a distinct command, and test and run could share a common invocation interface. These choices should follow actual usage and implementation feedback.

Illustrative usage:

```bash
dart validate ./procedures

dart run deployments.create --env local --input 'name=Campus Network'

dart test end-to-end --env incus

dart capture deployments.create --env documentation

dart document deployments.create --run run-000142 --output ./docs/generated
```

The CLI should provide stable machine-readable output and meaningful exit codes. Read-only verification must reject or otherwise prevent mutation-capable actions, not merely rely on naming conventions. For script steps, `dart verify` goes by the declared `mutates` and `destructive` flags (8.7).

`dart validate` should catch outcome definition errors where it can statically, such as two outcomes that can match at the same decision point, a `decide:` entry naming an undefined outcome, or a procedure without exactly one default outcome. Exit codes should distinguish a passed run, a failed run, an `unclassified` run, and an `incomplete` run.

A Go SDK should expose the same underlying capabilities without requiring consumers to shell out to DART. Optional server interfaces should be adapters over those capabilities, not distinct execution implementations.

## 15. Proposed Repository Layout for Consumer Projects

Procedures should generally live within the project they describe, not within DART itself.

```text
aether-ops/
├── cmd/
├── internal/
├── pkg/
├── web/
├── procedures/
│   ├── catalog.yaml
│   ├── installation/
│   │   ├── install.yaml
│   │   ├── upgrade.yaml
│   │   └── uninstall.yaml
│   ├── deployments/
│   │   ├── create.yaml
│   │   ├── configure.yaml
│   │   ├── delete.yaml
│   │   └── backup.yaml
│   ├── security/
│   │   ├── authentication.yaml
│   │   ├── authorization.yaml
│   │   └── certificate-rotation.yaml
│   └── troubleshooting/
│       ├── failed-deployment.yaml
│       └── disconnected-node.yaml
├── tests/
│   ├── environments/
│   │   ├── local.yaml
│   │   ├── docker.yaml
│   │   ├── incus.yaml
│   │   └── baremetal.yaml
│   └── suites/
│       ├── smoke.yaml
│       ├── regression.yaml
│       ├── security.yaml
│       └── end-to-end.yaml
├── docs/
│   └── authored/
├── skills/
├── AGENTS.md
└── dart.yaml
```

The layout is a suggested convention, not a mandatory directory structure. The schema and catalog should allow projects to organize definitions differently. Raw execution records should normally be kept outside source control or in a designated artifact store.

Generated documentation is not part of the default layout. It is regenerated on demand into an output location outside the repository, such as `dart document --output ../aether-ops-docs`, and published from there. A project may still choose to commit it, accepting that each generation replaces its screenshots (11.4). Script steps can live in a `scripts/` directory beside the procedures that use them.

## 16. DART Architecture

The preferred initial direction is to evolve DART directly, with clear separation between core execution and optional consumers or integrations.

```mermaid
flowchart TD
    CLI[CLI] --> S[Specification layer]
    SDK[Go SDK] --> S
    API[Optional API / MCP] --> S
    S --> E[Execution engine]
    E --> P[Infrastructure providers]
    E --> D[Interaction drivers]
    E --> R[Event and artifact store]
    P --> R
    D --> R
    S --> O[Output renderers]
    R --> O
    O --> T[Test reports]
    O --> G[Documentation]
    O --> A[Agent exports]
    R --> C[Capability coverage]
    S --> C
```

### 16.1 Specification layer

Owns schema versions, parsing, validation, catalog discovery, dependency resolution, typed input binding, and conversion to an internal execution representation.

### 16.2 Execution engine

Owns scheduling, action and assertion execution, state, session coordination, lifecycle management, cancellation, retries, outcome evaluation, and policy enforcement.

### 16.3 Infrastructure providers

Own provisioning, connection, discovery, and cleanup for supported environment types. Existing providers should be adapted rather than unnecessarily rewritten.

### 16.4 Interaction drivers

Own interface-specific operations and evidence capture. Return structured observations and errors to the execution engine.

### 16.5 Event and artifact store

Owns durable execution records, artifact metadata, storage, retrieval, integrity, and sensitivity classification. Rendering and reporting should depend on this representation, not live driver state.

### 16.6 Renderers and exporters

Own Markdown documentation, test reports, agent catalogs, skills exports, and other output formats. These should be able to operate independently of a live execution.

### 16.7 Backward compatibility

Introduce a new versioned procedure format while preserving the existing suite format where feasible. Consider translating legacy definitions into a common internal execution representation, allowing existing and new definitions to use the same engine incrementally.

A source audit should determine whether this is best implemented by extending current interfaces, introducing adapters, or refactoring the engine. Avoid a full rewrite before demonstrating that it is required.

## 17. Security, Privacy, and Operational Safety

As DART gains browser, API, infrastructure, and operational capabilities, it must treat execution and artifact publication as security boundaries.

- Use secret references instead of plaintext credentials in definitions.
- Avoid recording secrets in command arguments, environment dumps, headers, request bodies, terminal output, and execution events.
- Treat screenshots, DOM snapshots, recordings, browser traces, and packet captures as potentially sensitive.
- Separate internal diagnostic artifacts from artifacts approved for documentation or agent consumption.
- Prefer synthetic fixture data for documentation runs.
- Apply allowlists, redaction, and review where appropriate; do not assume generic redaction is sufficient for arbitrary artifacts.
- Enforce environment and target boundaries to prevent accidental execution against production.
- Classify actions by mutation, privileges, and destructiveness; require authorization where appropriate.
- Provide isolation, timeouts, cancellation, and resource limits for scripts and drivers.
- Require script steps to declare `idempotent`, `mutates`, and `destructive`, and enforce policy from those declarations.
- Do not let agents confirm manual steps unless a runtime policy allows it.
- Treat procedure definitions as executable code for trust and review purposes.
- Preserve enough audit history to explain what was executed, by whom or what, against which target, and with what result.
- Keep artifact retention and access policies configurable.

Production execution and test execution may share primitives, but they should have distinct policies and safeguards. Operational automation can be deferred while the foundational model accommodates it.

## 18. Related Projects and Prior Art

The proposed direction overlaps with established concepts such as executable specifications, specification by example, living documentation, and docs-as-code.

| Project | Relevant ideas |
| --- | --- |
| [Robot Framework](https://robotframework.org/) | Human-readable automation, extensible keywords, and executable specifications. |
| [Concordion](https://concordion.org/) | Living documentation, specification execution, and evidence-rich storyboards. |
| [Playwright](https://playwright.dev/) | Browser automation, accessibility selectors, screenshots, traces, and network observations. |
| [Python doctest](https://docs.python.org/3/library/doctest.html) | Documentation examples that also serve as executable tests. |
| [Agent Skills](https://agentskills.io/) | Portable instructions and reusable agent knowledge. |
| [Diátaxis](https://diataxis.fr/) | Organization of tutorials, how-to guides, reference, and explanation. |

DART's potential differentiation is the combination of infrastructure-aware execution, distributed testing, cross-interface verification, portable procedural knowledge, and evidence-backed documentation.

These projects should be studied for proven patterns and integrated where practical rather than copied wholesale.

## 19. Implementation Roadmap

### Development approach

All work for this evolution is collected on a separate long-lived branch in the DART repository named `next`, so the current version stays undisturbed while the new design is built. Feature branches for individual pieces merge into that branch rather than into main. Little is expected to change on main in the meantime; any changes that do land there are pulled into the branch. If the result is accepted once the proof of concept (section 20) has been evaluated, the branch is promoted to main. If it is not, main is unaffected.

### Phase 0: Architecture discovery

- Audit the existing DART schema, execution engine, providers, lifecycle, and reporting.
- Inventory reusable components and incompatibilities.
- Establish current test coverage and compatibility requirements.
- Define the smallest proof-of-concept workflow and select a representative application.
- Record architectural decisions and migration risks.
- Create the long-lived integration branch for this work.

### Phase 1: Procedure and execution foundation

- Define a minimal versioned procedure schema.
- Implement parsing, validation, stable identifiers, and input resolution.
- Establish shared action, assertion, observation, and result interfaces.
- Implement the `outcomes:` block, `decide:` decision points, terminal outcomes with `then:` steps, and the `unclassified` result.
- Implement manual steps, including `blocked` and `incomplete` handling for non-interactive runs.
- Implement `script.run` with the JSON stdin/stdout contract and required safety flags.
- Support existing CLI execution through the new procedure representation.
- Establish the structured event and artifact format.
- Preserve or adapt existing suite execution.

### Phase 2: Cross-interface interaction

- Introduce a browser automation driver using an existing mature implementation.
- Package it for offline sites: a bundled driver and browsers, or connection to a Playwright browser server on the network.
- Implement `script.playwright`, sharing the named browser session with surrounding `browser.*` steps.
- Expand HTTP interaction and structured response assertions as needed.
- Establish named sessions and cross-step output references.
- Support screenshots and diagnostic artifacts.
- Demonstrate a workflow combining CLI, browser, and API interactions.

### Phase 3: Verified documentation

- Add documentation metadata and capture profiles.
- Implement deterministic Markdown rendering.
- Regenerate documentation in full on demand into an output location outside the repository by default.
- Produce screenshot-backed guides and sanitized API examples.
- Add provenance, artifact approval, and documentation freshness checks.
- Integrate with an existing documentation publishing pipeline.

### Phase 4: Agent-native consumption

- Introduce a searchable procedure catalog.
- Publish machine-readable schemas and structured result interfaces.
- Provide human-readable procedure rendering without execution.
- Experiment with Agent Skills exports.
- Enable an agent to discover, execute, diagnose, and author procedures.
- Evaluate whether optional MCP or server integration is justified.

### Phase 5: Functional capability coverage

- Define capability inventories and mapping semantics.
- Import OpenAPI operations and other useful interface inventories.
- Track exercised, asserted, verified, negative, and documented coverage separately, using outcome names to identify verified negative scenarios.
- Add reports and configurable CI quality gates.

### Phase 6: Operational automation (optional expansion)

- Add stronger production execution policies and approvals.
- Support durable recovery and resumable procedures where semantics permit.
- Implement explicit compensation and cleanup workflows.
- Add reusable troubleshooting and operational runbooks.
- Evaluate multi-environment coordination and long-running operational requirements.
- Consider registered Go functions as a third script variant once DART is embedded as a library through the SDK.

## 20. Initial Proof of Concept

The first proof of concept should validate the architecture end to end before building a comprehensive DSL or plugin ecosystem.

Select an application with a web UI, REST API, and persistent backend. Aether Ops is a candidate; a smaller controlled fixture application may be preferable for developing and testing the DART implementation itself.

### 20.1 Workflow

1. Provision or start the application using existing DART capabilities.
2. Verify application health.
3. Authenticate through the browser.
4. Navigate to a page and create a resource using the UI.
5. Capture selected screenshots during the workflow.
6. Assert that the resource is visible in the UI.
7. Query the API and verify its response and corresponding resource.
8. Verify persistence independently, where feasible.
9. Produce a portable execution record with relevant evidence.
10. Render a Markdown guide using the original procedure and captured evidence.
11. Run a negative scenario separately, such as invalid credentials, that ends with its named outcome and runs its `then:` checks, without publishing it as the normal user guide.
12. Exercise at least one script step, such as waiting for the application to become ready.
13. Clean up the test resources and environment.

### 20.2 Acceptance criteria

- A single procedure is intelligible to a human or agent without DART installed.
- DART can execute it deterministically and evaluate explicit assertions.
- The same run verifies behavior across the browser and API interfaces.
- Screenshots and structured results are tied to stable procedure and step IDs.
- Generated documentation uses real artifacts from a compatible successful run.
- Documentation can be regenerated without rerunning the application.
- Internal verification steps can be excluded from user-facing output.
- A deliberately broken assertion causes a test failure and preserves diagnostic evidence.
- The negative scenario passes only when the run ends with its expected named outcome. A run that matches no outcome is reported as `unclassified` and fails.
- A script step's outputs are asserted in YAML, and a script reporting an outcome not listed in its step's `decide:` is an error.
- A manual step in a non-interactive run is marked `blocked`, and the run ends `incomplete`, not passed.
- Failed runs do not silently publish new verified documentation.
- Sensitive inputs are not present in published artifacts or ordinary result output.
- Existing representative DART tests continue to work or have a documented migration path.

### 20.3 Deliberately deferred from the proof of concept

A general plugin protocol, advanced workflow branching, a web dashboard, a distributed execution service, production runbook automation, a comprehensive coverage system, and LLM-powered runtime decision-making are not necessary to demonstrate the core idea. Terminal outcomes (8.5) are deliberately not general branching. Registered Go function scripts are also deferred.

## 21. Open Design Decisions

### 21.1 Settled in revision 2

| Area | Decision |
| --- | --- |
| Control flow and outcome handling | Named outcomes with per-step `decide:`. Every non-default outcome is terminal, with optional `then:` verification steps. No `only_for` filters and no general branching, loops, or conditions. Non-terminal results are observations (8.5). |
| Expected failures | Expressed as named outcomes with their own assertions. No match is `unclassified` (8.5, 10.2). |
| Manual steps | `manual:` steps with instructions, confirmation, optional evidence, and a timeout. `blocked` and `incomplete` in non-interactive runs. Agents need policy to confirm (8.6). |
| Escape hatch for complex logic | `script:` steps with `run:` and `playwright:` variants, a JSON stdin/stdout contract, assertions kept in YAML, and required safety flags. Go function scripts deferred (8.7). |
| Browser dependency offline | A packaging matter only: bundled driver and browsers, or a remote browser server on the network (9.1). |
| Generated documentation storage | Regenerated in full on demand, outside the repository by default. No perceptual diffing; churn is accepted (11.4). |
| Development approach | Built on a separate long-lived branch, with any changes on main pulled into it, and promoted to main if accepted (19). |

### 21.2 Still open

The following require investigation rather than premature commitment:

| Area | Decision to investigate |
| --- | --- |
| Procedure format | YAML-first, Markdown-first, or a canonical structured schema with Markdown views and sidecars. |
| Existing engine | Incremental extension, internal representation refactor, or compatibility adapter. |
| Procedure granularity | Small reusable operations versus larger user journeys, and how composition should work. |
| State model | Scoped variables, named sessions, outputs, concurrency, and dependency isolation. |
| Assertions | Typed predicates, eventual consistency, polling, and custom evaluators. |
| Driver integration | Go-native adapters, subprocess bridges, external plugins, or a combination. The browser driver is settled (21.3, browser driver integration); the general plugin question stays open. |
| Browser dependency | Which packaging route to support first for offline sites and CI, and whether alternatives to Playwright are needed. How DART drives Playwright is settled (21.3, browser driver integration). |
| Documentation rendering | Markdown dialect, templates, output location conventions, screenshot annotations, and authored-content integration. |
| Artifact storage | Local filesystem initially; eventual remote or content-addressed storage, retention, and encryption. |
| Safety | Secret providers, approval model, production policy enforcement, and artifact access controls. |
| Agent integration | Catalog discovery, skill generation, direct interpretation, SDK, and optional MCP boundaries. |
| Capability coverage | Inventory normalization, mapping granularity, verification requirements, and freshness. |
| Compatibility | Existing schema migration, versioning guarantees, and deprecation policy. |
| Project scope | Which operational features belong in DART itself versus an adjacent consumer or extension. |

### 21.3 Settled after revision 2

These follow-on questions were settled by the coordinator under Ben's go-ahead to run the project, and can be revisited at any phase review:

| Question | Decision |
| --- | --- |
| Decision-point timeout | `decide:` takes a bare list or a map form, `decide: { outcomes: [quota-exceeded], timeout: 30s }`. A procedure-level `defaults.decide_timeout` applies otherwise, with a built-in default of 30s. |
| Default outcome assertions | Allowed. They run once, after the last step, as the procedure's final check. |
| Browser driver integration | A small Node helper bundled with DART, which DART runs with Playwright and talks to over stdio JSON. `browser.*` steps and `playwright:` scripts run in that one process and share one live page, in any engine (Chromium, Firefox, WebKit). It can launch a browser or connect to a remote Playwright browser server. Node and Playwright are needed on the DART host only for browser features; the Go module gains no dependency. Decided by Ben, 2026-12-15. |
| Happy path at a decision point | DART polls the step's own assertions and the listed outcomes' assertions together until the timeout. The first to pass wins: the step's own assertions mean continue, an outcome's means that outcome. Neither within the timeout is `unclassified`. |
| Failing `then:` steps | The run records both the reached outcome and a status. A failed `then:` check gives the reached outcome with status `failed`. A suite expectation is met only when the outcome matches and the status is `passed`. |
| Cleanup after a terminal outcome | Configured cleanup runs after a terminal outcome exactly as it does after a failure or a successful run. |
| Script-reported outcomes | A script's reported outcome is a claim: that outcome's YAML assertions must also pass. If the outcome declares no assertions, the script's report is enough. |
| Manual steps and outcomes | A manual step may map answers to listed outcomes, for example `answers: { "no": install-failed }`, only where its `decide:` lists them. An unmapped "no" is an assertion failure. |
| Manual steps and `dart verify` | Manual steps take the same `mutates` and `destructive` flags as script steps. `dart verify` includes a manual step only when it is marked `mutates: false`. |
| Branch name | `next`. |
| Checkpoints and resume in procedures | A `checkpoint` step (`name`, `nodes`, `stateful`) snapshots environment nodes as the legacy checkpoint does, under the legacy naming rule and through the node's `Snapshotter`, and saves `checkpoints/<name>.json` in the run record: every earlier step's outputs, redacted, and a digest of each step up to the checkpoint, taken after `{{input.*}}` references are filled in but with secret references hashed as written, never their values. `dart run <proc> --env <env> --resume <record-dir>[#<name>]` (default: the last checkpoint) refuses with exit 2, with nothing run, if a step up to the checkpoint or an input changed, or a snapshot is missing; otherwise it restores the snapshots, reloads the outputs, continues from the next step, and writes a new record that links to the original (`resumed_from`) and marks the skipped steps `resumed`. `dart test` resumes exactly one case, named with `--case`. A checkpoint on `local` is a validate error; on a node type that cannot snapshot, a pre-flight one. Approved by Ben 2026-12-16. |
| Console step in procedures | A `console` session type drives the text console of an environment's virtual machine, reusing the legacy console's QMP keyboard, key map, `/dev/vcsa` screen reading, redactor and `sudo: auto\|always\|never` privilege model, which stay on the node. A session names its node, opens lazily once per run (per case in `dart test`), reconnects to QEMU for each action so it survives a reboot, and closes before the environment is cleaned up. Actions are `console.type` and `console.press`; waiting is the live assertion `console.text` (`contains` or `matches`, 5s default, bounded by its timeout or the decision's), which may open its session. Text from a secret is never recorded and is redacted from screen text; a failed step leaves its screen's text as evidence, and `capture.screenshot` covers console sessions. A node that cannot host a console refuses the run in pre-flight (exit 2). Approved by Ben 2026-12-16. |

## 22. Recommended Direction

Keep DART's existing identity and evolve it toward a declarative system interaction and verification framework. Introduce executable procedures as the shared foundation, make structured execution evidence a first-class output, and implement testing, documentation, and agent-facing knowledge as consumers of that foundation.

Prefer small, independently testable components and deterministic execution. Add functionality only after a narrow end-to-end proof of concept demonstrates that the abstractions work together.

The long-term vision is a system where development teams maintain a library of proven operational knowledge alongside their software. Tests verify that knowledge within defined conditions, documentation communicates it, and agents reuse it to perform work and extend the system.

DART provides the mechanism that connects these activities without requiring each project to maintain several divergent descriptions of the same behavior.
