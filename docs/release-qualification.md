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
| `release-candidate-static-cross-compile-<os>-<arch>` | A broken build, archive or package on any of the 7 release targets, and a deb, rpm, apk or archive that lacks a file listed in `scripts/check_packages/required/`, a maintainer script, or the binary's executable bit. Nothing is published. |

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
| `release-candidate-e2e-ec2 / …` | The EC2 suite in [`tests-integration.yaml`](../.github/workflows/tests-integration.yaml): install, upgrade from the latest release, configure, start with the startup log guard, and diagnose, on Linux, Windows and Docker hosts. |
| `release-candidate-e2e-image` | The candidate's linux/amd64 container image, built the way the release builds it, for the Helm jobs. |
| `release-candidate-e2e-image-scan` | The Orca container image scan (the same scan `orca.yaml` runs on `main`, weekly and on demand) on the candidate image. It fails if the scan fails or the Orca token is unavailable, so a skipped scan never passes the gate. |
| `release-candidate-e2e-helm-configs` | Every agent config that the [helm-charts](https://github.com/observeinc/helm-charts) agent chart renders, by default and in each example, validated with the candidate's binary. |
| `release-candidate-e2e-helm-kind / …` | The helm-charts kind suite, with the candidate image in every agent workload. |

## Nightly sample app

The release-candidate suite runs on a pull request. The
[`Nightly sample app`](../.github/workflows/nightly-sample-app.yaml) workflow
tests the other image a release goes through, `dev-nightly`, the one that
[`Release Nightly Version`](../.github/workflows/release-nightly.yaml) pushes to
the private ECR repository that eng pulls from. It starts when a nightly run
finishes successfully, or by hand with **Run workflow** (an optional
`image_tag`, `dev-nightly` by default).

It pulls the image, starts a kind cluster and installs the helm-charts agent
chart with that image in every agent workload. It then installs the
OpenTelemetry Astronomy Shop demo with its telemetry pointed at the agent's
forwarder, and `scripts/nightly_sample_app/verify.sh` checks that:

- every agent container runs the image under test, not the chart's pinned one,
  and none restarts at any point during the check;
- the forwarder's OTLP receiver, the only door for the demo's telemetry, accepted
  logs, metrics and spans, and the forwarder's Observe exporters sent them;
- no agent pod refused or failed to send any data. These counters only grow, so
  the first non-zero value fails the run at once and names the counter.

A failed run prints the cluster's pods, events and agent logs. The job summary
names the image by its digest and the version it reports.

This is the check that the release process otherwise asks a person to do by
hand after a nightly: run the demo against the nightly image and look for its
data in the tenant. The data goes to the tenant that the `OBSERVE_URL` and
`OBSERVE_TOKEN` secrets name, with the cluster name `observe-agent-nightly-ci`,
so a person can still open Kubernetes Explorer and APM there. The check does not
query the tenant; a token that Observe rejects shows up as failed sends.

The job needs a runner with about 10 GB of free memory: the demo asks for 6.6 GB
and the agent for 2 GB. To run the same steps against another cluster, set the
variables at the top of `scripts/nightly_sample_app/deploy.sh` and
`verify.sh`, with the image already available to its nodes.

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
