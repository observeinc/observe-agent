# Release qualification

A pull request that should be qualified as a release candidate, such as an
upgrade of the OpenTelemetry Collector, gets the `release-candidate` label.
The label runs a qualification suite, defined in
[`.github/workflows/release-candidate.yaml`](../.github/workflows/release-candidate.yaml),
on the pull request's head commit and again on every later push while the
label stays. One check, `release-candidate-gate`, reports the verdict.

## Who adds the label

A person with write, maintain or admin access adds the label when the pull
request is ready to qualify. A label added by a GitHub App or by someone
without write access does not count, and neither does the label on a pull
request from a fork, whose runs get no secrets: in those cases the gate
fails without running the suite.

## How the gate decides

`release-candidate-gate` passes when:

- the pull request has no label and is not a pull request into `main` opened
  by the `observe-baby-bots` GitHub App, or
- the label counts and the suite passed on the current head.

In every other case it fails. A bot pull request into `main` therefore stays
red until a person adds the label and the suite passes, and removing the
label turns it red again. Other pull requests without the label pass in
seconds.

Some rules keep that verdict honest:

- **Every event decides again.** Pushes, label changes, edits and base
  changes all run the workflow, because GitHub shows the newest run's
  checks. A run on a head whose suite jobs all passed in an earlier run
  reuses that result instead of running the suite again; the reusing run's
  suite jobs show as skipped.
- **Only a push or the label runs a failed suite again.** Any other event
  on a labeled pull request (editing its title or body, adding or removing
  any other label, reopening it) reuses the head's earlier suite result,
  pass or fail, and runs the suite only if none has finished on the head
  yet. To run a failed suite again, push, remove and re-add the label, or
  re-run the failed jobs. After the label is added again or the base
  changes, such an event runs a failed suite again, as a push does.
- **Only a new push cancels a run.** Any other event waits for the running
  suite on the same head.
- **The gate fails closed.** If `release-candidate-decide` fails, the gate
  fails too.
- **Re-runs check again.** `release-candidate-decide` reads the pull
  request as it is when it runs, not as the event saw it. Before it passes,
  the gate checks that the head, base, label and labeler are still what
  decide judged; otherwise it fails, and the newest run decides.

## What the suite runs

The jobs fall into two tiers, named so that tools can tell them apart:
`release-candidate-decide`, `release-candidate-static-*`,
`release-candidate-e2e-*` and `release-candidate-gate`.

**Static jobs** are deterministic, need nothing outside this repository, and
are fixed with a code change here.

| Job | What it catches |
| --- | --- |
| `release-candidate-static-unit` | `make go-test` on Linux. Besides the unit tests, it holds the snapshots below and the startup log guard for the Linux and Docker configs. |
| `release-candidate-static-configs-macos`, `-windows` | The same validation, snapshots and startup checks for the macOS and Windows configs. |
| `release-candidate-static-cross-compile-<os>-<arch>` | A broken build, archive or package on any of the 7 release targets, and a deb, rpm, apk or archive that lacks a file listed in `scripts/check_packages/required/`, a maintainer script, or the binary's executable bit, and a package over its limit in `scripts/check_packages/size_limits.json`. Nothing is published. |
| `release-candidate-static-distro-<distro>` | The candidate's amd64 deb, rpm or apk, installed with the package manager of Debian 12, Ubuntu 22.04 and 24.04, Rocky 9, Amazon Linux 2023, openSUSE Leap 15 or Alpine in a container, the binary run as the `observe-agent` user, and the package removed. A container has no systemd, so the service does not start; the image gets `sudo` and `setcap` first, because the package scripts call them. |

The snapshots and checks they run:

- **Bundled config validation** (`Test_ValidateOtelConfig`): every bundled
  config builds with the real components, so a key an upstream release
  removed fails here instead of at startup.
- **Feature gates** (`observecol/testdata/feature_gates.yaml`): a gate
  added, removed or moved to another stage.
- **Component inventory** (`observecol/testdata/components.yaml`): a
  component added, removed or renamed, or a stability change.
- **Effective configs** (`internal/commands/config/test/print-config/`):
  each bundled config with every component default filled in, per OS, so a
  changed upstream default shows up as a diff.
- **Self-telemetry contract**: the metrics that `observe-agent status`
  reads are still served.
- **Startup log guard**: no warning or error at startup beyond the reviewed
  entries in `observecol/testdata/startup_log_allowlist.yaml`.
- **Data arrival** (`TestDataArrival`): with host monitoring on and the
  endpoint pointed at a local fake, host metrics and a log line arrive, with
  the bearer token and the `host_name` and `os_type` labels. A config that
  validates and starts can still export nothing. The test takes about 90
  seconds, because CPU utilization needs two scrapes.

**End-to-end jobs** need cloud infrastructure or another repository, and can
fail on infrastructure. A person reviews these failures; a flake is re-run,
and a real failure may need a change outside this repository.

| Job | What it catches |
| --- | --- |
| `release-candidate-e2e-ec2 / …` | The EC2 suite in [`tests-integration.yaml`](../.github/workflows/tests-integration.yaml): install, upgrade from the latest release, configure, start with the startup log guard, the service lifecycle, and diagnose, on Linux, Windows and Docker hosts. The lifecycle test stops, starts and restarts the service, checks that a stop leaves no process, that the Linux service runs as `observe-agent`, and that systemd restarts it after `kill -9`. The uninstall test, on the deb and rpm hosts, removes the package and checks that the service stops and is disabled, the binary goes and the config stays, then installs the package again. |
| `release-candidate-e2e-image` | The candidate's linux/amd64 container image, built the way the release builds it, for the Helm jobs. |
| `release-candidate-e2e-image-scan` | The Orca container image scan (the same scan `orca.yaml` runs on `main`, weekly and on demand) on the candidate image. It fails if the scan fails or the Orca token is unavailable, so a skipped scan never passes the gate. |
| `release-candidate-e2e-helm-configs` | Every agent config that the [helm-charts](https://github.com/observeinc/helm-charts) agent chart renders, by default and in each example, validated with the candidate's binary. |
| `release-candidate-e2e-helm-kind / …` | The helm-charts kind suite, with the candidate image in every agent workload. |

## Package size limits

`scripts/check_packages/size_limits.json` caps each package kind at about 10%
above the largest package of the latest release. A dependency upgrade that
fails the cap needs a reason, such as a new component, in the pull request
before a person raises the limit; the job lists every package's size in its
step summary.

## Updating snapshots

A snapshot failure prints the command that regenerates the file. Review the
diff before you regenerate: a removed component, a changed default or a
re-staged gate changes what the agent does, and usually needs an entry in
`observecol/upcoming_changes.yaml`.

```sh
go test ./observecol -run 'TestFeatureGateSnapshot|TestComponentsSnapshot' -update
go test ./internal/commands/config -run TestPrintConfigSnapshot -update
```

Effective-config goldens only regenerate on their own OS. When one differs
in CI, the job uploads the regenerated file as an artifact named
`goldens-<OS>` (in the unit test workflow) or `release-candidate-goldens-<OS>`
(here). Download it, review it and commit it.

## The startup log guard

Upstream announces most removals as warnings at startup, a release or more
ahead. The guard fails on any line at warn level or above that the agent
logs before the collector's "Everything is ready" line, unless an entry in
`observecol/testdata/startup_log_allowlist.yaml` matches it. Each entry has a
pattern, a reason and an optional `until`: the agent version that must no
longer log the line. Once the next minor release after the latest one
reaches `until`, the entry itself fails the guard, so the cause gets fixed
before that release ships. The Go test `TestStartupLogGuard` and the EC2
suite's `test_start` both read the file.
