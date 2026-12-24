# Acceptance Tests

This module contains the reusable Soperator acceptance runtime: embedded Godog
feature files, shared step definitions, and a runner for executing checks
against an existing Soperator cluster. It supports open-source Soperator
validation and external runners that reuse public Soperator scenarios against
another Soperator-based environment.

Cluster lifecycle is intentionally outside this module. Create, select, update,
and delete the target cluster in the caller, then pass Kubernetes access to the
runner through a kube context.

## Contributing scenarios

Coding agents should use `$e2e-scenario-development` before designing, adding,
or materially changing an acceptance scenario. Human contributors can read
[AGENTS.md](AGENTS.md) directly. It defines the required design review,
tagging, skip-versus-fail, implementation, cleanup, and development-cluster
validation practices.

## Test accounts

Scenarios create these accounts when needed. Pro E2E enables PAM Slurm adoption
and exempts the accounts that need worker SSH without a running job:

| Account | Scenarios | Pro PAM policy |
| --- | --- | --- |
| `bob` | Internal SSH, Enroot, system settings, NCCL environment, accounting and infrastructure node loss | Exempt |
| `dockeruser` | Docker over SSH | Exempt |
| `soperatoradopt` | Adoption denial, cgroup and session lifecycle | Non-exempt |
| `soperatoradoptlimits` | Resource limits of SSH sessions adopted into a job | Non-exempt |

Account names are defined in `acceptance/internal/sharedsteps/test_users.go`.
Keep the Pro exemptions in `internal/e2e/values.go` synchronized with this list.
The non-exempt accounts are separate so adoption jobs and cleanup do not
interfere with the direct-SSH scenarios or each other. Other environments may
configure different PAM policies; scenarios inspect the effective policy.

## Accounting privacy coverage

The heavy [accounting privacy scenario](acceptance/features/accounting.feature)
enables `PrivateData=jobs,usage,users`. It checks job records with `sacct` and
access to users and associations with `sacctmgr`, before and after restarting
accounting.

Behavioral coverage of `PrivateData=usage` through `sreport` is deferred. The
scenario does not check for non-empty own usage or hidden foreign usage, either
before or after restart. It does not wait for hourly usage rollups, which would
make the scenario too slow. Job data from `sacct` does not test `sreport` privacy.

The scenario has `@sequential` because it changes shared SlurmDBD settings,
reconfigures Slurm, and restarts accounting. It runs in the sequential suite
before concurrent scenarios start.

## Standalone CLI

> !!! WARNING !!!
> These tests mutate the target cluster. Run them only against a dev cluster
> or another environment that is safe to change.
> !!! WARNING !!!

Build the standalone acceptance binary from the Soperator repository root:

```bash
go -C e2e build -o ../bin/acceptance ./cmd/acceptance
```

Run the shared suite against an existing cluster:

```bash
bin/acceptance run \
  --kubectl-context <dev-context> \
  --output-dir e2e-artifacts/acceptance
```

The target Soperator version controls which version-tagged scenarios are run.
The CLI resolves it in this order:

1. `--soperator-version`
2. Flux HelmRelease discovery through the provided kubectl context

Use `--soperator-version` for a manual override, for example
`--soperator-version 5.0.0`. If the flag is omitted, the CLI uses kubectl to
discover the version from the target cluster.

Flux discovery reads the standard Soperator HelmRelease
`flux-system/flux-system-soperator-fluxcd-soperator`. It uses
`status.lastAppliedRevision` when present and falls back to
`status.lastAttemptedRevision` when the applied revision is empty. If discovery
cannot resolve a version, the CLI fails before running scenarios and asks for
`--soperator-version`.

`run` flags:

- `--kubectl-context`: required. All local kubectl calls use this context.
- `--slurm-cluster-name`: optional, defaults to `soperator`.
- `--soperator-version`: optional target Soperator version. Full
  `major.minor.patch` is required, with optional suffix allowed for deployed
  versions, for example `4.1.5-reb85d0e5`.
- `--run-unstable`: optional, defaults to `false`; when false, scenarios tagged
  `@unstable` are excluded.
- `--run-heavy`: optional, defaults to `false`; when false, scenarios tagged
  `@heavy` are excluded. Enabling it includes heavy scenarios alongside ordinary
  scenarios. Heavy and unstable controls are independent.
- `--scenario`: optional. Runs all compatible scenarios in the provided feature
  file, or the single scenario at an exact `Scenario:` line, for example
  `features/internal_ssh.feature:3`. May be repeated. Scenarios tagged
  `@manual` run only when selected this way; without selectors they are
  excluded regardless of the other flags.
- `--output-dir`: required. The runner writes Cucumber and JUnit reports plus
  per-scenario artifacts into this directory. Under TeamCity, scenarios are
  also reported directly through native test service messages and JUnit files
  are placed in the `junit/` subdirectory to avoid duplicate test imports.
- `--concurrency`: optional, defaults to `8`; maximum concurrent scenarios in
  `soperator-parallel`. The sequential suite always uses concurrency 1. Set this
  to `1` for a baseline with the same reservation enforcement and scenario set.
- `--worker-acquire-timeout`: optional, defaults to `90m`; maximum wait to acquire
  a complete worker set. An earlier caller deadline still applies.

Steps that need a specific worker kind query live Slurm and NodeSet state at
scenario time. They skip when the required capacity is not configured, but fail
when it is configured and too few workers are usable. Scenarios that cover all
workers also fail on partial degradation. CPU, GPU, and topology tags in feature
files are descriptive only; no current runner or workflow consumes them.

For focused manual runs on a dev cluster, pass the scenario location:

```bash
bin/acceptance run \
  --kubectl-context <dev-context> \
  --output-dir e2e-artifacts/acceptance \
  --scenario features/internal_ssh.feature:3
```

In the GitHub Actions **E2E test soperator** workflow, use the optional
`scenarios` field to select the same feature paths or exact scenario lines.
Separate multiple selectors with commas, semicolons, or whitespace, for example
`features/internal_ssh.feature:3, features/observability.feature:3`.
Separators can be mixed; repeated separators and surrounding whitespace are
ignored. Feature paths must not contain these separators.
Each selector is passed as a separate `--scenario` argument. Leave the field
empty to run all compatible scenarios subject to the tag filters below.
Paths refer to features in the selected **E2E repo branch**.
The workflow's optional `scenario_concurrency` input defaults to `8`, including
when it is empty. The resolved number is passed explicitly to the runner and
shown in workflow logs, the summary and PR status comments. Set it to `1` for a
baseline. PR commands use `8`.

On a PR, use `/e2e [terraform-branch] --scenarios="<selectors>"` or
`/e2e-full [terraform-branch] --scenarios="<selectors>"`. Use the same
separators as the workflow input. Double quotes are optional for lists without
whitespace; use double quotes when the list contains spaces:

```text
/e2e --scenarios="features/internal_ssh.feature:3, features/observability.feature"
/e2e my-terraform-branch --scenarios=features/internal_ssh.feature:3
```

The Terraform branch defaults to `main`. Omit `--scenarios` or pass an empty
list to keep the default scenario selection. The same tag filters apply.
The PR branch must contain the updated workflow inputs (`run_heavy`,
`scenarios`, and `soperator_build_sha`). PR commands pass the captured head SHA
to pin the requested build commit.

The default CLI, manual workflow, and `/e2e` exclude both `@heavy` and
`@unstable`. `/e2e-full` enables heavy scenarios and still excludes unstable
ones. Both PR commands support the optional Terraform branch and `--scenarios`;
other flags are rejected. Periodic runs always include heavy scenarios and
exclude unstable ones. Explicit scenario selectors still obey these filters.
`@manual` scenarios are excluded from every run that has no selectors, including
periodic ones, and run only when a selector names their feature file or line.
The heavy and unstable filters still apply to them, so a `@manual @heavy`
scenario is run with a selector plus `--run-heavy` (or `/e2e-full`).

### Suite execution

The standalone CLI runs scenario-level `@sequential` exclusions in the
`soperator` suite first, then all remaining selected cases in
`soperator-parallel` with native Godog concurrency 8 by default and native
worker reservations enabled. Sequential exclusions keep their existing
ownership behavior. The second suite still runs if the first fails; the runner
returns the combined failures after all suites finish.

Each suite preserves feature-list and scenario declaration order, including
Scenario Outline examples. Version, manual, heavy, unstable and caller tag
filters apply to both partitions. Every `@sequential` tag has an adjacent
`# Sequential: ...` comment naming the shared resource or assertion that
worker reservations do not isolate. New untagged scenarios must acquire all
workers they use and keep shared state independent.

`@heavy` usually marks long scenarios (about four minutes or more), based on
observed durations such as
[the MDC_B200 run](https://github.com/nebius/soperator/actions/runs/40326945727).
Very important coverage may remain untagged so it stays in default manual runs.
Membership is maintained in feature files; the runner does not classify
durations dynamically. A scenario can carry both `@heavy` and `@unstable`.

Scenario paths are aliases for embedded features. These select the same
scenario without reading a feature file from disk:

```text
features/active_checks.feature:3
e2e/acceptance/features/active_checks.feature:3
./e2e/acceptance/features/active_checks.feature:3
/checkout/soperator/e2e/acceptance/features/active_checks.feature:3
```

The aliases work in the binary's `--scenario`, PR comments' `--scenarios`,
and the GitHub workflow's `scenarios` field. The optional line must identify
the exact `Scenario:` or `Scenario Outline:` line. CLI arguments can be
quoted; workflow and PR selector lists retain their comma, semicolon, and
whitespace separators, so individual paths in those lists cannot contain spaces.

## Build selection and notifications

GitHub E2E resolves its build before selecting a profile or creating a cluster.
For non-scheduled runs, including PR comments and manual UI runs, it selects
the latest build for the target commit and pins that build run. A queued or
running build is polled every 30 seconds for up to one hour. New commits or
builds do not change the selection. A failed, cancelled, unavailable, timed-out,
or unusable build skips E2E with a reason; it never falls back to an older build.
API and authentication errors fail the workflow. PR comments show the waiting
build and final result. An E2E skip leaves acceptance jobs skipped, although
the overall workflow can finish successfully.

Periodic runs retain the search for a successful build with valid, unexpired
version metadata among the latest 15 first-parent commits. Only periodic runs
(`is_scheduled=true`) using default refs send failure alerts to Slack.
Direct manual runs and PR commands use `is_scheduled=false`.

Note: Some scenarios use the local `nebius` CLI.

Collect a reusable cluster snapshot before or after acceptance:

```bash
bin/acceptance collect-artifacts \
  --kubectl-context <dev-context> \
  --slurm-cluster-name soperator \
  --output-dir e2e-artifacts/snapshots/before-destroy
```

The common snapshot contains Kubernetes, Soperator, FluxCD, Slurm,
and jail diagnostics. FluxCD saves ConfigMap values referenced by HelmRelease
`spec.valuesFrom` in `values-from/configmaps.json`.
Add `--nebius-project-id <project-id>` to include Managed
Kubernetes clusters and node groups. When that optional flag is omitted, the
`mk8s` collector creates no files and does not invoke the Nebius CLI.
If Terraform fails before a Kubernetes context is available, omit
`--kubectl-context` and provide `--nebius-project-id`; the command will skip the
Kubernetes-bound collectors and still capture Managed Kubernetes state.

Collectors are dependency-bound and reusable by another E2E runtime:

```go
type Collector interface {
	Name() string
	Collect(ctx context.Context, destination string) error
}
```

Managed E2E can compose the common constructors with collectors built from its
own runtime dependencies. `artifacts.CollectAll` runs all collectors, keeps
successful output when another collector fails, and records the failure in the
affected collector directory.

## Reusable Runner API

Use `github.com/nebius/soperator/e2e/acceptance` from another Go runner when you
want to reuse the shared Soperator scenarios for a different Soperator cluster
type.

```go
suite := acceptance.SoperatorSuite("5.0.0")
suite.Source.Paths = []string{"features/internal_ssh.feature:3"}
suite.Tags = "~@custom_only"
suite.ExcludeUnstable = false
suite.ExcludeHeavy = true
suite.ExcludeManual = false

runner, err := acceptance.NewRunner(acceptance.RunnerConfig{
	KubectlContext:         kubectlContext,
	SlurmClusterName:       "soperator",
	TargetSoperatorVersion: "5.0.0",
	OutputDir:              "e2e-artifacts/acceptance",
	Suites:                 acceptance.ConcurrentSuites(suite, 1),
})
```

`KubectlContext` is required and is the normal way to point the runner at the
target cluster. `SlurmClusterName` defaults to `soperator` when omitted.
`TargetSoperatorVersion` is normalized once and stored in static
`framework.ClusterInfo`. The caller controls scenario selection through
`SuiteConfig.Source.Paths` and Godog tag filtering through `SuiteConfig.Tags`.
`SuiteConfig.ExcludeHeavy`, `ExcludeUnstable` and `ExcludeManual` independently
exclude their respective tags. `SoperatorSuite` preserves heavy coverage for
library callers; the standalone CLI explicitly excludes it unless `--run-heavy`
is set. `SoperatorSuite` excludes `@manual` scenarios; a caller that selects
them through `Source.Paths` clears `ExcludeManual`, as the CLI does for
`--scenario`.

`SuiteConfig.Concurrency` controls native Godog scenario concurrency and
defaults to 1. `ConcurrentSuites(suite, concurrency)` partitions a caller's
suite into sequential exclusions at concurrency 1 and the remaining cases at
the requested concurrency. The first keeps the original name; the second adds
`-parallel`. The helper disables native ownership on the first and preserves
the caller's explicit `WorkerReservations` setting on the second, even at
concurrency 1. Ordinary suites and existing library callers remain sequential
unless configured otherwise. All configured suites run even after an earlier
failure, and their errors are combined.

`ConcurrentSuites` also enables `StableCommands` for the concurrent suite, including
at concurrency 1. With the default runtime, the runner creates one temporary
command Pod after scenario and tag filtering, reusing the deployed login image,
jail initialization and mounts, Munge and optional SSSD. Its startup runs only
command clients, without starting SSHD, Docker or the login proxy. It has separate labels and is outside product
login Services and HPA. The Pod stays available through every scenario's cleanup
and worker reservation finalization, and is deleted once at the end of the run.
Deletion also runs after cancellation or failed startup. Sequential exclusions
keep their existing command path, including infrastructure node-loss probes.

Ordinary commands use `Runtime.Jail()`. Product login checks use
`framework.Login(runtime)` and retain shared login access through cleanup.
Login-mutating scenarios acquire `framework.AcquireLoginMutation(ctx)` before
their baseline; this excludes product login observations while ordinary commands
continue on the temporary Pod. Without that built-in endpoint, command scopes
conservatively take shared login access for each foreground command. This also
covers custom runtimes and direct `SuiteConfig.Concurrency` configuration.
Custom runtimes with their own isolated `Jail()` endpoint can expose a separate
`Login() CommandScope` to keep product probes on real login Pods.

Tailscale cleanup requires a Ready replacement after an accepted or ambiguous
delete. An explicit API rejection leaves the scenario failed without waiting for
a replacement that the request did not initiate.

`SuiteConfig.Tags` uses Godog's native syntax: `&&` means AND, comma means OR,
and `~` negates a tag. Parentheses are unsupported. The runner applies suite
partitioning and exclusions to every OR branch.

When `OutputDir` is set, each scenario receives matching runner and jail paths
through `framework.ScenarioArtifacts(ctx)`. Product-specific steps can write
their own files directly to those paths without registering a collector.

Failed NVIDIA report downloads and Enroot image-artifact waits save
`<worker>-diagnostics.txt` in the runner's scenario directory before cleanup.
These best-effort snapshots include processes, locks, TCP connections, and
report/cache file metadata, with a 30-second total collection deadline. NVIDIA
failures also retain wrapper output there and copy available worker reports to
the jail scenario directory as `*.partial.log.gz` (at most 16 MiB per file).
Enroot snapshots include the job's current stdout/stderr tails.

`acceptance.SoperatorSuite(targetSoperatorVersion)` embeds the public Soperator
feature files, registers public Soperator steps, enables the default shared
filters, and filters scenarios by `@soperator_version_...`. Custom runners can
add their own suites. Each suite is a separate Godog suite with its own feature
source, tag expression, step registrars, version axes, and report files. Suite
names are required, must be unique, and must match `^[A-Za-z0-9._-]+$`; reports
are written as `<suite>.cucumber.json` and `<suite>.junit.xml`. Under TeamCity,
JUnit reports are written as `junit/<suite>.junit.xml`; native test messages are
the source of the build's test counts, statuses, and durations. TeamCity
messages are emitted after each scenario completes, including the measured
duration from the same scenario start time used by the acceptance log for
passed, failed, and skipped scenarios.

Step registrars receive static `framework.ClusterInfo` and the shared
`framework.Runtime` interface:

```go
func registerProductSteps(sc *godog.ScenarioContext, info *framework.ClusterInfo, runtime framework.Runtime) {
	productSteps := newProductSteps(info, runtime)
	productSteps.RegisterSteps(sc)
}
```

Suites with no version axes are passed through unchanged. Suites with axes are
filtered before Godog starts:

```go
productSuite := acceptance.SuiteConfig{
	Name:   "product",
	Source: productFeatures,
	Tags:   "@smoke && ~@slow",
	VersionAxes: []acceptance.ScenarioVersionAxis{
		acceptance.SoperatorVersionAxis("5.0.0"),
		acceptance.VersionAxis("@product_version_", "1.8.2"),
	},
	StepRegistrars: []acceptance.StepRegistrar{
		acceptance.SharedStepRegistrar(),
		registerProductSteps,
	},
	ExcludeUnstable: true,
}
```

Every scenario must have exactly one `@soperator_version_...` tag. Put the tag
on the scenario itself and use an explicit full patch-version constraint such as
`@soperator_version_>=5.0.0`. This tag means the scenario runs only when the
normalized target Soperator version satisfies the constraint. Shorthand forms
such as `@soperator_version_>=5.0` are intentionally rejected. Comma means AND
and `||` means OR, for example
`@soperator_version_>=4.1.0,<4.4.0||>=5.0.0,<6.0.0`.

The runner stores and uses a normalized target Soperator version for filtering.
Suffixes and build metadata are stripped before comparison, so
`4.1.5-reb85d0e5` is stored and compared as `4.1.5`.

Custom suites that also depend on Soperator behavior should include both the
custom product axis and the Soperator axis. Custom scenarios can reuse public
Soperator step definitions by registering `acceptance.SharedStepRegistrar()` in
that suite. All suites are configured before the run starts. Scenario-local
fields such as selected workers, Slurm job IDs, and ActiveCheck job IDs are
owned by the shared step objects and reset before and after every shared
scenario.

Create independent step objects inside each registrar invocation; Godog invokes
registrars separately for every scenario. Keep scenario-specific files, SSH
identities and artifacts separate, and scope assertions and cleanup to owned
resources. Worker reservations do not isolate shared login Pods, configuration
or jail files. Synchronize unavoidable shared initialization across the complete
read-modify-write operation, or document a sequential exclusion.

## Static Suites

External runners should build all suites before constructing the runner:

```go
productSuite := acceptance.SuiteConfig{
	Name: "product",
	Source: productFeatures,
	VersionAxes: []acceptance.ScenarioVersionAxis{
		acceptance.SoperatorVersionAxis("5.0.0"),
		acceptance.VersionAxis("@product_version_", "1.8.2"),
	},
	StepRegistrars: []acceptance.StepRegistrar{
		registerProductSteps,
	},
}

runner, err := acceptance.NewRunner(acceptance.RunnerConfig{
	KubectlContext:         kubectlContext,
	TargetSoperatorVersion: "5.0.0",
	Suites: []acceptance.SuiteConfig{
		acceptance.SoperatorSuite("5.0.0"),
		productSuite,
	},
})
```

The runner does not perform run-level cluster discovery. Per-scenario checks
that need fresh cluster state should query Kubernetes or Slurm through
`framework.KubectlClient`, `framework.SlurmClient`, or a caller-owned client.

## Framework Helpers

External runners can use `github.com/nebius/soperator/e2e/acceptance/framework` for
common Kubernetes, Slurm, and worker primitives:

- `Exec`: command execution interface.
- `Runtime`: `Exec` plus polling and logging, used by shared steps and external suites.
- `ClusterInfo`: static SlurmCluster name and target Soperator version.
- `KubectlClient`, including `GetJSON`, `NodeSets`, `WorkerPods`, and
  `WorkerPodForSlurmNode`.
- `SlurmClient`, including `NodeInfo`, `NodeInfoOnce`, `JobInfo`,
  `MainPartitionNodeNames`, `WaitForJobRunning`, and `WaitForJobGone`.
- `WorkerSelector`, `WorkerSnapshot`, and `WorkerInfo` for retaining live Slurm
  state and configured NodeSet capacity, plus
  `PickWorkers`/`PickCPUWorkers`/`PickGPUWorkers` for selecting usable workers,
  plus `WorkerSnapshot.PickWorkersByType` for CPU/GPU selection by type name.
- `WorkerSnapshot.WithDocker` for restricting all worker pools and configured
  capacity to Docker-enabled NodeSets before applying the same selectors.
- `SkipIfInsufficientWorkers` for mapping insufficient-worker selections to
  skipped Godog scenarios.
- `SbatchJob`, `SbatchOptions`, `ShellQuote`, `BashLC`, and `WorkerNames`.
- `WaitForWithJobAlive` and `AnnotateWithJobLog` for polling while a Slurm job
  is still alive and attaching useful job logs to failures.
- `WaitForJobSucceeded` for waiting for a batch job to leave the queue and
  complete successfully in accounting. The caller supplies the execution
  timeout; accounting has an additional two-minute grace period. Missing or
  nonterminal accounting records remain pending, terminal failures fail
  immediately, and errors include available accounting and job output.
- `RunTargetedWorkerSmoke` for a bounded CPU (`hostname`) or GPU (`nvidia-smi -L`
  with one GPU allocated) check on a selected worker. `WorkerInfo.HasGPU`
  selects the command. `TargetedWorkerSmokeTimeout` is the four-minute total
  budget, including the remote command's three-minute limit.
- `WaitForInstanceRemoval` and `WaitForUsableReplacement` for checking that a
  worker's old Compute instance disappears and its Slurm node becomes usable
  on a different instance.

Concrete public Soperator step structs are intentionally internal. Reuse shared
steps through `acceptance.SharedStepRegistrar()` and add caller-specific steps
through additional `StepRegistrar` values.

## Worker reservations

Worker reservations let scenarios acquire complete worker sets through native
Slurm whole-node reservations. Membership stays fixed through worker restarts
and replacements. The target must allow Slurm administrative operations and
Kubernetes discovery reads.

The standalone CLI enables reservations for its concurrent suite, including
when `--concurrency=1`. Library callers opt in with
`SuiteConfig.WorkerReservations = true`; the runner creates a scope for each
scenario and finalizes it after scenario cleanup. `SoperatorSuite` leaves this
setting disabled so existing library callers retain their configured behavior.

Replacement, worker rollout, system-check, stuck-job recovery and VM stop/start
steps create a native scope when their suite has none, and borrow an existing
scope when provided. Ownership covers restoration and fresh worker registration.
VM stop/start uses the framework's finite
lease limits (8h by default) instead of a separate one-hour reservation. Unknown
or still-pending Compute operations fail cleanup without preventing lease release
once submissions and jobs settle and ownership is verified.
VM stop/start does not delete reservations by name prefix.

External callers can manage scopes directly. Share a `ReservationManager` across
scenarios targeting the same cluster to reuse discovery reads:

```go
func checkGPUWorker(ctx context.Context, manager *framework.ReservationManager,
    selector *framework.WorkerSelector, runtime framework.Runtime,
) (result error) {
    ctx = framework.WithWorkerReservation(ctx, manager, "GPU smoke")
    defer func() {
        result = errors.Join(result, framework.FinishWorkerReservation(ctx, runtime))
    }()

    workers, err := selector.Acquire(ctx, framework.WorkerRequirements{
        Kind: "GPU", Count: 1,
    })
    if err != nil {
        return err
    }
    return framework.RunTargetedWorkerSmoke(ctx, runtime, workers[0])
}
```

Acquire every required worker before recording baselines or changing cluster
state. `Acquire` selects a complete set; `Reserve` acquires an explicit list.
Requirements can restrict worker kind, NodeSet, names, Docker support and idle
state. To reserve a whole NodeSet, pass all its logical worker names together.
An existing reservation does not expand when the NodeSet scales.

`AcquireAny` refreshes ordered alternative requirements on each retry and reserves
one complete available set. Generic rollouts use it to prefer an available CPU
NodeSet and immediately fall back to GPU capacity when CPU sets are unavailable.
Their topology checks run only for available candidates; assertion baselines are
refreshed after acquisition.

Within a scope, `PickWorkers`, `PickCPUWorkers` and `PickGPUWorkers` acquire
workers and wait for unavailable configured capacity. Outside a scope they
select immediately. Snapshot selection is always read-only. Insufficient
optional configured capacity returns `InsufficientWorkersError`, which callers
can map to a skip with `SkipIfInsufficientWorkers`. Library acquisition defaults
to two hours; the standalone CLI defaults to 90 minutes. Both respect an earlier
caller deadline and provide best-effort fairness.

### Submitting work

Use `SubmitBatch` for batch jobs and `RunSlurm` for `srun`/`salloc`. These helpers
bind allocations to the scope and support `RunAsUser`, including `sudo -iu`.
Keep an explicit `Nodelist` when assertions require particular workers; the
helpers validate membership and control the requested node count. `JobID` on
`RunSlurm` selects an existing step only if its allocation belongs to the lease.
Direct launch mode (`--no-allocate`/`-Z`) is not supported in a bound command.

`Args` contains self-contained option argv entries such as `--mem=128M` or `-c1`.
Pass executable arguments separately to `RunSlurm`, or use `Wrap` for batch
scripts. `ExtraFlags` accepts shell fragments only for unscoped batch calls.
Custom runtime adapters should return `CommandError` with separate stderr and
execution errors to support classified retries. Opaque submission errors remain
uncertain and are not automatically retried.

`RunReservationUtility` supplies reservation/time environment variables to an
external utility after an optional login-user switch. Utilities that override
these through CLI flags or another user switch need an adapter applying
`WithWorkerReservationJobFlags` at the actual submission boundary; its callback
keeps admission open until the adapter finishes. Keep returned job
IDs for assertions and mid-scenario operations; final cleanup discovers jobs by
reservation, including submissions whose IDs were lost.

### Cleanup and limits

Restore scenario state and finish verification, including recovery smoke jobs,
then stop background producers before calling `FinishWorkerReservation`.
Finalization closes submission admission, awaits in-flight operations, drains
reservation jobs and epilogs, verifies recovery, and deletes the lease. It runs
after cancellation and returns the same result on repeated calls.

Leave ordinary job draining to finalization. When external cleanup needs stopped
allocations first, stop producers and call `DrainWorkerReservation` before removing
those resources. It uses the configured job drain budget and keeps ownership for
the remaining cleanup and finalization.

The runner also tracks cleanup errors for unleased scenarios, including
sequential exclusions, through a lightweight `WithWorkerCleanup` scope. It
preserves ordinary worker selection and submission behavior. External callers
using this scope report its errors with `FinishWorkerReservation` after their
cleanup. Required restoration failures reported through
`RecordWorkerCleanupError` fail the suite even when Godog classifies the
scenario as skipped; TeamCity reports them as failures too.

The runner also treats errors returned by registrar `After` hooks as unsafe
restoration failures. Return an `After` error only when required cleanup or
recovery failed; log best-effort diagnostic errors instead. These errors fail
the suite even when finalization releases the reservation.

Use `RequireReservedHost` before a host-wide disruption to check ownership of
sibling workers. Report unsafe restoration with `RecordWorkerCleanupError`.
Restoration and recovery failures remain test failures, but do not prevent
reservation release after submissions and jobs settle and ownership is verified.
Waiting scenarios can reuse released workers when they pass the normal health
checks, including after later recovery. Leftover scenario state may cause further
test failures. Unsettled submissions or jobs, unverified ownership, and deletion
errors still prevent release; diagnostics identify the reservation and workers.

Set profile limits with `RunnerConfig.ReservationOptions` or
`WithReservationOptions` before creating a scope:

| Option | Default |
| --- | --- |
| `LeaseDuration` | 8h |
| `JobTimeLimit` | 2h |
| `JobDrainTimeout` | 15m |
| `RecoveryTimeout` | 5m |
| `RequireActiveRecovery` | false; healthy powered-down workers are accepted |

Explicit job time limits must leave room for cleanup before lease expiry.
Observed power transitions receive the configured Slurm timeout plus one minute
from each worker's first observation. `WorkerAcquireTimeout` overrides the
acquisition budget; `WorkerCleanupTimeout` optionally caps finalization without
shortening scenario restoration.

## Package Layout

- `acceptance`: public runner API, embedded feature files, suite configs,
  and shared step registrar.
- `acceptance/framework`: public helper types for command execution, static
  cluster info, Kubernetes JSON queries, Slurm jobs, worker selection, retries,
  and shell quoting.
- `acceptance/internal/sharedsteps`: concrete public Soperator step
  implementations and scenario cleanup/reset.
- `acceptance/internal/kubeobjects`: Kubernetes object shapes used by shared
  framework helpers and steps.
- `acceptance/internal/reports`: Godog report format construction and native
  TeamCity service-message output.
- `cmd/acceptance`: standalone runner for an already deployed cluster.

## Synchronization

The acceptance implementation mirrors the standalone `soperator-e2e`
repository. Keep shared source and tests synchronized, while treating this
README, module manifests, and repository-level metadata as location-specific.

GitHub Actions keeps two refs separate:

1. Soperator/workflow ref: the Soperator repository ref used to run the E2E
   code and select the Soperator build artifact to deploy according to the policy
   above.
2. Terraform repo ref: the `nebius-solution-library` ref used for cluster
   creation. It defaults to the Soperator/workflow ref, but can be overridden
   independently.

The workflow reads the target Soperator version from the selected build artifact
and uses it for Terraform deployment and scenario filtering. When new tests or
behavior are added, the scenarios must be tagged with the full version lower
bound where that behavior exists, for example `@soperator_version_>=5.0.0`.
