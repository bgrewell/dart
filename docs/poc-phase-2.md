# Phase 2 proof of concept

The [Phase 1 proof of concept](poc-phase-1.md) ran the workflow of the
[evolution plan](design/evolution-plan.md), section 20.1, through the
fixture app's API and on its node. Phase 2 adds what a person does: it
signs in and creates a deployment **in a real browser**, with
screenshots, and checks the same deployment through the API and in the
data file on the node, in the same run. The negative scenarios go
through the browser too.

It is a suite of its own, beside the Phase 1 suite, which is unchanged:

```text
examples/fixture-app/
├── poc.yaml             the Phase 1 suite, through the API
├── poc-browser.yaml     the Phase 2 suite, through the browser and the API
└── procedures/
    ├── session-authenticated.yaml   sign in through the browser
    ├── deployments-create-ui.yaml   create through the UI, check through the API, the node and the session
    ├── scripts/deployments-table.mjs   a Playwright script that reads the deployments table
    └── ...                          the Phase 1 procedures, which both suites share
```

## The procedures

### `fixture.session.authenticated`

Signs in through the sign-in page (20.1 step 3): it opens the page,
fills in the username and the password, and signs in. Signed in, the
deployments page shows the user's name. It takes three screenshots: the
sign-in page, the filled-in form, and the page after signing in. The
password comes from a secret, so its field is masked in every
screenshot: DART paints over a field filled from a secret before it
takes the picture.

Its sign-in step decides two outcomes. Each checks the alert the page
shows, and each `then:` step goes back to `/deployments` in the same
browser and checks it is sent to the sign-in page again: still signed
out.

| Outcome | When |
|---|---|
| `success` | The deployments page, with the user's name. |
| `invalid-credentials` | "Invalid username or password". |
| `account-disabled` | "Account disabled": the fixture's `disabled` user, with its own password. |

### `fixture.deployments.create-ui`

A procedure of its own beside the API-only `fixture.deployments.create`,
which the Phase 1 suite keeps using. It has the shape of the plan's
8.2 example: browser steps a person would follow, then the checks
behind the page, in one run.

| Step | Through | What it does | 20.1 step |
|---|---|---|---|
| `open`, `username`, `password`, `sign-in` | browser | Signs in, as `fixture.session.authenticated` does; screenshot of the deployments list before. | 3, 5 |
| `new`, `name` | browser | Opens the new-deployment form, and fills in the name; screenshot of the form. | 4, 5 |
| `create` | browser | Creates it: the list shows its row (`browser.visible` of the cell); screenshot of the result. Decides `quota-exceeded`. | 4, 5, 6 |
| `table` | `playwright:` script | Reads the whole deployments table into JSON: `{"rows": [...], "count": N, "row": {...}}`. The YAML asserts the row is there once, and every ID's form. | 6, 12 |
| `api-lists-it` | API | The API lists as many deployments as the table shows, and the same ID, name and `created_at` for the new one (`json.count`, `json.equals`). | 7 |
| `stored-on-node` | CLI | `cat` of the data file on the node holds its ID and name. | 8 |
| `api-sign-in`, `whoami` | API, HTTP session | Signs in to the API with an `http` session of its own, and `/api/whoami` names the same user. | 7 |

The last four steps are marked `documentation: { include: false }`: they
are the run's checks, not what a person does, and a guide generated in
Phase 3 leaves them out. The schema has the key already, and `dart
validate` checks it; nothing reads it yet.

At the quota, the form shows the API's `429` error, "Deployment limit
reached", and the `create` step decides `quota-exceeded`. Its `then:`
steps check that nothing was left behind: the API does not list the
name, and the deployments table, in the same browser, does not show it
(with a screenshot).

**The script is there for what YAML does badly.** Comparing the table
the page shows with the API's list needs the whole table at once: its
row count, and the new row's three cells. That is a loop over rows, so a
short function returns the table as JSON, and the YAML keeps every
check. The function takes the name it looks for as an input, as a
step's output paths are not templated.

**Each case signs in itself.** `dart test` gives each case browser
sessions of its own, so a signed-in browser does not carry from the
`sign-in` case to the `create` case. `fixture.deployments.create-ui`
therefore signs in with its own steps rather than `requires:
[fixture.session.authenticated]`, which would claim a dependency that
does not hold. Composing procedures is not part of Phase 2.

### `fixture.app.start`

The Phase 1 procedure, with two more inputs, `admin_password` and
`disabled_password`, which its script gives the app. Both default to
empty, so the Phase 1 suite, which passes neither, runs as before, with
no user able to sign in. They are strings rather than secrets, as a
secret input cannot have a default; the browser suite gives them from
secrets, which are redacted wherever they appear.

## The suite

`poc-browser.yaml` runs nine cases, in order, against one app:

| Case | Procedure | Expects | 20.1 step |
|---|---|---|---|
| `install` | `fixture.app.install` | `success` | 1 |
| `start` | `fixture.app.start` | `success`: a quota of 1, `--ready-after 3s`, and both users' passwords | 1 |
| `wait-ready` | `fixture.app.wait-ready` | `success` | 2, 12 |
| `sign-in` | `fixture.session.authenticated` | `success` | 3, 5 |
| `create` | `fixture.deployments.create-ui` | `success`, creating `campus-1` | 3 to 9 |
| `over-quota` | `fixture.deployments.create-ui` | `quota-exceeded`, refusing `campus-2` through the form | 11 |
| `invalid-credentials` | `fixture.session.authenticated` | `invalid-credentials`: the admin user with the disabled user's password | 11 |
| `account-disabled` | `fixture.session.authenticated` | `account-disabled` | 11 |
| `stop` | `fixture.app.stop` | `success` | 13 |

The negative cases pass only when their run ends with the outcome they
expect, and their `then:` steps pass. They are cases of the suite, as
`over-quota` is in Phase 1, not part of its success path. The cases
depend on each other's state as in Phase 1, and `stop` runs last
whatever the others did.

The secrets are three: `fixture_token`, `fixture_admin_password` and
`fixture_disabled_password`. The wrong password for
`invalid-credentials` is a secret too, so nothing a case types is in the
suite in the clear.

## Running it

Both need the fixture app, DART, and a browser for DART: Node 20 or
later, and Playwright with Chromium (see [Browser](procedures.md#setup)
in the procedures reference):

```bash
make fixture-app
go build -o bin/dart ./cmd/dart
bin/dart browser install --engine chromium     # once: Playwright and Chromium, where DART finds them
umask 077
printf 'fixture_token: %s\nfixture_admin_password: %s\nfixture_disabled_password: %s\n' \
  "$(openssl rand -hex 16)" "$(openssl rand -hex 12)" "$(openssl rand -hex 12)" > fixture-secrets.yaml
```

### On this machine

```bash
bin/dart test examples/fixture-app/poc-browser.yaml --path examples/fixture-app \
  --env examples/fixture-app/env-local.yaml --secrets fixture-secrets.yaml
```

The app listens on `127.0.0.1:8088`, which must be free.

### On LXD

```bash
bin/dart test examples/fixture-app/poc-browser.yaml --path examples/fixture-app \
  --env examples/fixture-app/env-lxd.yaml --secrets fixture-secrets.yaml
```

As for Phase 1, this needs LXD and the `lxc` CLI, and creates an
`ubuntu:noble` container in the `dart-fixture` project for the run,
removing it after. The app runs in the container; **the browser runs on
the machine DART runs on**, and reaches the app at the container's
address, `{{env.nodes.app.ipv4}}`, as the API steps do. Nothing in the
container needs a browser.

### In CI

The `test` job installs Chromium with `dart browser install`, runs
the suite against `env-local.yaml` with secrets made for the run, and
uploads its record with the others, as `poc-run-records`. The job then
checks the record: that each expected screenshot is a PNG, and that no
secret is in any file of it. A Playwright trace would be the exception,
as it holds what was typed, so traces stay off (the sessions' default),
and the job fails if one was kept. The LXD variant is not run in CI.

## A run

On this machine:

```text
$ bin/dart test examples/fixture-app/poc-browser.yaml --path examples/fixture-app \
    --env examples/fixture-app/env-local.yaml --secrets fixture-secrets.yaml
fixture.poc-browser Fixture app proof of concept, in the browser

  environment set up: ✓ app  3ms

  ✓ install  fixture.app.install  outcome success  passed  50ms
  ✓ start  fixture.app.start  outcome success  passed  443ms
  ✓ wait-ready  fixture.app.wait-ready  outcome success  passed  2841ms
  ✓ sign-in  fixture.session.authenticated  outcome success  passed  1618ms
  ✓ create  fixture.deployments.create-ui  outcome success  passed  2062ms
  ✓ over-quota  fixture.deployments.create-ui  outcome quota-exceeded  passed  2253ms
  ✓ invalid-credentials  fixture.session.authenticated  outcome invalid-credentials  passed  1760ms
  ✓ account-disabled  fixture.session.authenticated  outcome account-disabled  passed  1702ms
  ✓ stop  fixture.app.stop  outcome success  passed  371ms
  environment cleaned up: ✓ app  0s

passed in 13041ms: 9 passed
```

On LXD, the container's setup and removal add about 23 seconds:

```text
  environment set up: ✓ lxd platform, ✓ local, ✓ app  17.941s
  ...
  environment cleaned up: ✓ local, ✓ app, ✓ lxd platform  5.298s

passed in 38189ms: 9 passed
```

With `-v`, each case shows its steps and their assertions. A decision
shows what was weighed:

```text
      ✓ sign-in  Sign in  172ms
          → outcome invalid-credentials
            the step's own assertions did not pass
              ✗ browser.url: expected URL matching /deployments$, got http://127.0.0.1:8088/login
              ✗ browser.text: expected testid "user" with text equal to "admin", got no element matches
            outcome invalid-credentials passed
              ✓ browser.text (role alert with text equal to "Invalid username or password")
            outcome account-disabled did not pass
              ✗ browser.text: expected role alert with text equal to "Account disabled", got "Invalid username or password"
      ✓ invalid-credentials/still-signed-out  Check the deployments page still asks to sign in  98ms
          ✓ browser.url (URL matching /login$)
```

### The run's record

The suite's record is as in Phase 1, and each browser case adds its
evidence. From the LXD run:

```text
dart-artifacts/run-20261215T174536Z-faaef0/
├── manifest.json        the environment, the secrets' names (fixture_admin_password,
│                        fixture_disabled_password, fixture_token), never their values
├── environment.json     app's ipv4 is the container's address, 10.24.133.187
└── cases/
    ├── sign-in/screenshots/
    │   ├── open-sign-in-page.png            the empty sign-in page
    │   ├── password-credentials.png         the filled-in form, the password field painted over
    │   └── sign-in-after-sign-in.png        the deployments page, with the user's name
    ├── create/
    │   ├── screenshots/
    │   │   ├── sign-in-deployments-before.png   the list before: no deployments yet
    │   │   ├── name-new-deployment-form.png     the form, with campus-1 filled in
    │   │   └── create-after-create.png          the list, with campus-1's row
    │   ├── browser/network.jsonl   every request the page made: the sign-in's 303, the form's POST
    │   ├── api/                    each API step's request and response: api-lists-it.json,
    │   │                           api-sign-in.json (its form's password as ***), whoami.json
    │   ├── logs/table.stderr.log   the script's log: "the table has 1 deployment(s)"
    │   ├── logs/browser-helper.log the browser helper's log: each operation and its duration
    │   ├── results.json            every step, assertion and output: the table's rows, the
    │   │                           API's matching row, the data file's
    │   ├── manifest.json           drivers: Playwright 1.65.2 on node 22.24.0, Chromium
    │   │                           159.0.8154.6, the helper's digest, and where Playwright
    │   │                           was found ("source": "env"); sessions ui (browser), api (http)
    │   └── definitions/            the procedures and the script, as they ran
    ├── over-quota/screenshots/
    │   ├── create-after-create.png          the form, showing "Deployment limit reached"
    │   └── not-in-the-table-deployments-after-refusal.png   the then: step's list, without campus-2
    ├── invalid-credentials/   results.json: "decision": {"result": "outcome", "step": "sign-in",
    │                          "outcome": "invalid-credentials"}; browser/console.jsonl has the
    │                          page's 401 for the refused sign-in
    └── ...
```

Every screenshot is named `<step id>-<name>.png`, so it is tied to the
stable procedure and step that took it, as are its entries in the
case's `results.json`. None of the record's files holds a secret: CI
searches it for each one.

## Against the acceptance criteria

The criteria of the evolution plan, section 20.2, with what changed
since Phase 1 in bold:

| Criterion | Phase 2 | How |
|---|---|---|
| A single procedure is intelligible to a human or agent without DART installed. | Met | `deployments-create-ui.yaml` reads as the steps a person follows, then the checks behind them, each titled. |
| DART can execute it deterministically and evaluate explicit assertions. | Met | As in Phase 1; the browser sessions fix their viewport, density, color scheme, motion, locale and time zone, so the pages, and their pictures, are the same each run. |
| The same run verifies behavior across the browser and API interfaces. | **Met** | `create` creates through the browser, then checks through the API (the list, and `/api/whoami` in an HTTP session), and on the node (the data file), in one run. |
| Screenshots and structured results are tied to stable procedure and step IDs. | **Met** | Screenshots are `<step id>-<name>.png` under each case's run, and listed with their step in `results.json`. |
| Generated documentation uses real artifacts from a compatible successful run. | Phase 3 | The record keeps what it needs: the definitions as they ran, and the screenshots. |
| Documentation can be regenerated without rerunning the application. | Phase 3 | |
| Internal verification steps can be excluded from user-facing output. | **Partly** | The four checks behind the page are marked `documentation: { include: false }`, which `dart validate` checks. Leaving them out is Phase 3's generator's job. |
| A deliberately broken assertion causes a test failure and preserves diagnostic evidence. | Met | As in Phase 1; a browser step that fails also keeps a screenshot and the page's DOM. |
| The negative scenario passes only when the run ends with its expected named outcome. A run that matches no outcome is reported as `unclassified` and fails. | Met | **Through the browser now**: `invalid-credentials` and `account-disabled` are decided on the sign-in step, and `quota-exceeded` on the form's create; each `then:` checks what the refusal left. |
| A script step's outputs are asserted in YAML, and a script reporting an outcome not listed in its step's `decide:` is an error. | Met | As in Phase 1, and **a `playwright:` script** whose table the YAML asserts, and compares with the API. |
| A manual step in a non-interactive run is marked `blocked`, and the run ends `incomplete`, not passed. | Met | As in Phase 1. |
| Failed runs do not silently publish new verified documentation. | Phase 3 | Nothing is published yet. |
| Sensitive inputs are not present in published artifacts or ordinary result output. | Met | **The passwords too**: typed into the browser from secrets, they are painted over in screenshots, sent as `***` in the API record, and in no file of the record, which CI checks. A Playwright trace holds what was typed, so traces stay off for this suite. |
| Existing representative DART tests continue to work or have a documented migration path. | Met | As in Phase 1; the Phase 1 suite runs unchanged. |

20.1 step by step:

| Step | Phase 2 | Where |
|---|---|---|
| 1. Provision or start the application | Met | `install`, `start`; on LXD, a container made for the run. |
| 2. Verify application health | Met | `wait-ready`. |
| 3. Authenticate through the browser | **Met** | `sign-in`, and the first steps of `create`. |
| 4. Navigate to a page and create a resource using the UI | **Met** | `create`: the new-deployment link, the form and its button. |
| 5. Capture selected screenshots | **Met** | Seven named screenshots across the cases, the password masked. |
| 6. Assert that the resource is visible in the UI | **Met** | `create`'s `browser.visible` of the row, and the `table` script's rows. |
| 7. Query the API and verify its response and corresponding resource | Met | `api-lists-it` compares the API's list with the table; `whoami`. |
| 8. Verify persistence independently | Met | `stored-on-node` reads the data file on the node; the Phase 1 suite also restarts the app. |
| 9. Produce a portable execution record | Met | Every run, with its screenshots and browser logs. |
| 10. Render a Markdown guide | Phase 3 | |
| 11. Run a negative scenario separately | **Met, through the browser** | `invalid-credentials`, `account-disabled` and `over-quota`; not publishing them as the user guide is Phase 3's. |
| 12. Exercise at least one script step | Met | `wait-ready`'s `run:` script, and the `table` `playwright:` script. |
| 13. Clean up | Met | `stop`, and on LXD the container's removal. |

## Follow-ups

- Procedures that compose, or a case's sessions that a later case can
  reuse, so a procedure can `require` a signed-in browser instead of
  signing in itself.
- Templated step output paths, or a warning from `dart validate` where
  one holds `{{...}}`: today the reference is left in the path as
  written, and the output matches nothing.
- A warning from `dart validate` for an optional input with no default
  that a step references: a run that does not give it fails when the
  step runs.
- The generated guide (Phase 3), which will leave out the steps marked
  `include: false` and use this suite's screenshots.
