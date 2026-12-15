# DART Documentation

Reference documentation for DART. Start with the
[project README](../README.md) if you are new — it covers installation
and the common workflows; these pages are the complete details.

| Page | Contents |
|---|---|
| [Node types](node-types.md) | `local`, `docker`, `docker-compose`, `lxd`, `ssh`: every option, remote daemons, ISO boot, security defaults |
| [Test types](tests.md) | Every test type, plus retries, timeouts, skips, captures, variables, and tags |
| [Evaluation reference](evaluation.md) | Every `evaluate` check: exit codes, output matching, numeric bounds, JSON paths, timing |
| [Setup and teardown steps](steps.md) | Every step type: commands, packages, files, templates, snapshots, checkpoints, waits; `doc:` blocks and collecting files |
| [Command line](cli.md) | Flags, exit codes, reports, artifacts and the manifest, and CI integration |
| [Procedures](procedures.md) | The versioned procedure and suite format (`kind: procedure`, `kind: suite`), `dart validate` and `dart run` |

## Working notes

- [Code reviews](reviews/) — findings and resolutions from the review
  passes over each area of the codebase, kept so decisions aren't
  re-litigated.
