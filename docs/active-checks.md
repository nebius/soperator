# Active Checks – Health and system checks framework

This doc describes the Active Checks framework in soperator.

## Overview

Active Checks is a framework for running benchmarks and system tests across Kubernetes and Slurm environments.

The framework helps to:
- Verify node health and overall cluster stability.
- Validate and accept new hardware in data centers.
- Apply and confirm system changes (e.g., package updates).
- Run GPU/CPU, network/IB, filesystem, and other targeted checks.

Active Checks supports two execution modes:
- **Kubernetes Jobs** – checks running as scheduled or one-time jobs inside Kubernetes.
- **Slurm Jobs** – checks running on some or all Slurm nodes to validate compute hardware and environment.

Deployment follows a **GitOps model**: Flux deploys ActiveCheck CRs to clusters. The `soperatorActiveChecks` HelmRelease is enabled by default in `helm/soperator-fluxcd` and deploys the `helm-soperator-activechecks` chart after the Slurm cluster and `soperatorchecks` controller release.

Slurm cluster customers may apply custom Active Check CRs to the cluster (independently of Flux) too.

## Architecture diagram

<img src="images/activecheck_diagram.png" width="100%" height="auto"/>

## Components

This section explains the main building blocks of the Active Checks framework, following the architecture diagram.

- **Flux**  
  GitOps tool that deploys the [soperator-activechecks Helm chart](https://github.com/nebius/soperator/tree/main/helm/soperator-activechecks).  
  Through this chart, Flux ensures that ActiveCheck CRs and controllers are consistently deployed across clusters.

- **Active Check CRs**  
  The core custom resources used to define checks.
    - A single CR with a `checkType` field that can be either `k8sJob` or `slurmJob`.
      (See [ActiveCheck CRD](#activecheck-crd) for details.)

- **Active Check Controller**  
  Watches Active Check CRs and creates Kubernetes **CronJobs** for each of them (1:1 mapping).  
  For details of reconciliation logic, see [Controllers](#controllers).

- **Active Check Jobs (K8s or Slurm)**  
  Standard Kubernetes Job resources created by CronJobs.
    - K8s Active Check Jobs: run directly inside Kubernetes.
    - Slurm Active Check Jobs: submit one Slurm Job batch per Active Check Job.

- **Active Check Jobs Controller**  
  Watches Active Check Jobs (K8s and Slurm).
    - Collects job results (for Slurm-based jobs via the [Slurm API client](https://github.com/nebius/soperator/blob/main/internal/slurmapi/client.go)).
    - Updates statuses of the parent Active Check CRs (see [Status fields](#status-fields)).
    - Executes reactions based on the outcome of the checks (see [Reactions fields (spec)](#reactions-fields-spec)).

- **Slurm Jobs**  
  Real Slurm jobs created by a Slurm Active Check K8s Job.
    - A batch may consist of one or many Slurm jobs.
    - Job output is written to `/opt/soperator-outputs/local/slurm_jobs/` inside the jail. The directory is node-local (worker boot disk), so each output file is only visible on the worker that ran the job; the observability stack collects it with a per-node collector.

- **Slurm Workers**  
  Compute nodes in the Slurm cluster where Slurm jobs execute.  
  These are the targets for most hardware acceptance and performance tests.

- **Slurm Nodes Controller**
  Watches Slurm nodes and drained workers.
    - Sets `HardwareIssuesSuspected` on the Kubernetes nodes of workers drained with health-check reason prefixes when node replacement is enabled; the platform then replaces the node.

- **Image Storage**
  Stores container images that provide the environments needed for running checks.
    - **K8s Check Job Image** – environment for checks executed as Kubernetes Jobs.
    - **Slurm Check Job Image** – environment for submitting Slurm jobs.

## ActiveCheck CRD

The **ActiveCheck** resource (`slurm.nebius.ai/v1alpha1`) defines one health check.  
The **[Active Check Controller](#1-active-check-controller)** ensures each `ActiveCheck` CR corresponds to exactly one **Kubernetes CronJob**.  
CronJobs create Kubernetes Jobs on schedule, which either run the check directly (K8s mode) or submit a Slurm batch (Slurm mode).

### Top-level `spec` fields

- **`spec.name`** *(string)* — Logical name used for generated CronJob/Jobs.
- **`spec.slurmClusterRefName`** *(string)* — Name of the SlurmCluster to target.
- **`spec.checkType`** *(enum: `k8sJob`|`slurmJob`)* — Selects execution mode.
- **`spec.schedule`** *(string)* — Cron schedule in standard Kubernetes Cron format.
- **`spec.suspend`** *(bool)* — If `true`, pauses scheduling without deleting resources.
- **`spec.activeDeadlineSeconds`** *(int64)* — Timeout for each *CronJob-run*.
- **`spec.successfulJobsHistoryLimit`** *(int32)* — How many successful Job objects to retain.
- **`spec.failedJobsHistoryLimit`** *(int32)* — How many failed Job objects to retain.
- **`spec.runAfterCreation`** *(bool)* — Run once immediately after the CronJob is created.
- **`spec.updateStrategy`** *(enum: `none`|`runOnJobSpecChange`, default: `none`)* — What to do when CronJob spec is updated.  
  - `none` - do nothing  
  - `runOnJobSpecChange` - trigger new job execution when the rendered Job template changes (schedule, suspend and history limits are ignored).
    A script-only edit that keeps the same ConfigMap name leaves the rendered Job spec unchanged. This includes inline `slurmJobSpec.sbatchScript`, which the controller stores in a ConfigMap.
- **`spec.dependsOn`** *(string[])* — Names of other ActiveChecks (same namespace) that must complete before this one runs.  
  A check will not run until dependencies with `runAfterCreation: true` have reached **Complete** status. For Slurm checks, **Skipped** is also treated as ready.

#### Mode-specific options

**`spec.k8sJobSpec` (Kubernetes checks)**
- **`spec.k8sJobSpec.jobContainer`** *(ContainerSpec)* — Container image and command/args for the check.
- **`spec.k8sJobSpec.mungeContainer`** *(ContainerSpec)* — Optional Munge sidecar for Slurm auth.
- **`spec.k8sJobSpec.scriptRefName`** *(string)* — Name of a `ConfigMap` containing a custom script at key `script.sh`.

**`spec.slurmJobSpec` (Slurm checks)**
- **`spec.slurmJobSpec.jobContainer`** *(ContainerSpec)* — Container image and command/args for Slurm submission.
- **`spec.slurmJobSpec.mungeContainer`** *(ContainerSpec)* — Munge sidecar for Slurm auth.
- **`spec.slurmJobSpec.sbatchScriptRefName`** *(string)* — Name of a `ConfigMap` containing an sbatch script at key `sbatch.sh`.
- **`spec.slurmJobSpec.sbatchScript`** *(string, multiline)* — Inline sbatch script. May contain `#SBATCH` directives and shell logic; can invoke `srun`.
- **`spec.slurmJobSpec.eachWorkerJobs`** *(bool)* — Run on **each worker** using **separate Slurm jobs**.
- **`spec.slurmJobSpec.maxNumberOfJobs`** *(int64)* — Upper bound on how many workers get a job per run. If less than the number of workers, a random subset of that size runs. `0` = every worker.

### Reactions fields (spec)

- **`spec.successReactions`** *(Reactions)* — Actions to take when a Slurm run **succeeds**.
- **`spec.failureReactions`** *(Reactions)* — Actions to take when a Slurm run **fails**.

`Reactions` supports:
- **`drainSlurmNode`** — Drain affected Slurm nodes.
- **`commentSlurmNode`** — Add a failure comment to affected nodes.

Reactions are evaluated by the **Active Check Jobs Controller** after Slurm runs.  
Affected nodes are derived from the Slurm job’s node list (`GetNodeList()`).

### `status` fields

- `observedGeneration` — ActiveCheck generation last processed by the controller, including submission of any update-triggered Job.
- `jobSpecHash` — Hash of the last processed rendered Job specification.

#### `status.k8sJobsStatus`
- **`lastTransitionTime`** *(time)* — Last status change.
- **`lastJobScheduleTime`** *(time)* — Last CronJob schedule event.
- **`lastJobSuccessfulTime`** *(time)* — Time of last successful Job.
- **`lastJobName`** *(string)* — Name of the last Job.
- **`lastJobStatus`** *(enum)* — One of:
    - `Active` — Job currently running.
    - `Complete` — Job finished successfully.
    - `Failed` — Job failed (reactions do **not** apply for K8s jobs).
    - `Suspended` — Job was suspended.
    - `Pending` — Job created but not yet started.
    - `Unknown` — State could not be determined.

#### `status.slurmJobsStatus`
- **`lastTransitionTime`** *(time)* — Last status change.
- **`lastRunId`** *(string)* — Identifier of the last Slurm batch run.
- **`lastRunName`** *(string)* — Name of the last Slurm run.
- **`lastRunStatus`** *(enum)* — One of:
    - `InProgress` — Run is still ongoing.
    - `Complete` — Run finished successfully (**success reactions may apply**).
    - `Failed` — Check failed (**failure reactions may apply**).
    - `Error` — Error in job submission or check implementation.
    - `Cancelled` — Check was cancelled.
    - `Skipped` — Check intentionally did not submit a Slurm job: a per-worker check found no eligible node, for example a GPU-required check on a cluster without available GPU nodes.
- **`lastRunFailJobsAndReasons`** *(array)* — List of `{ jobID, reason }` for failed jobs in the last run.
- **`lastRunErrorJobsAndReasons`** *(array)* — List of `{ jobID, reason }` for error jobs in the last run.
- **`lastRunCancelledJobs`** *(array)* — List of job IDs for cancelled jobs in the last run.
- **`lastRunSubmitTime`** *(time)* — Submission time of the last run.

## Execution Modes

Execution depends on `spec.checkType`.  
In both cases, the Active Check Controller creates a CronJob (1:1 with CR) which then spawns Jobs.

### Shared concepts
- **Kubernetes CronJob** → schedules the runs.
- **Kubernetes Job** → executes a single run.
- **Images**:
    - *K8s Check Job Image* → used in `k8sJob`.
    - *Slurm Check Job Image* → used in `slurmJob` for submitting.

### Kubernetes Jobs (`k8sJob`)
- The CronJob spawns a Kubernetes Job that runs the check inside the cluster.
- Logs are available directly in the Job’s Pod.
- No reactions are applied; only status is updated.

### Slurm Jobs (`slurmJob`)
- The CronJob spawns a Kubernetes Job that **submits a Slurm batch job**.
- Batch may contain one or many Slurm jobs.
- Logs are written under `/opt/soperator-outputs/local/slurm_jobs/` — node-local on the worker that ran the job.
- A per-worker check (`eachWorkerJobs`) that requests GPUs must set the `ACTIVE_CHECK_REQUIRES_GPU=true` environment variable in its job container, however it requests them (for example through `SBATCH_GPUS_PER_NODE`). It is then submitted to GPU nodes only. Nothing is inferred from the sbatch script.
- A per-worker check is skipped when no node is eligible to run it: all candidate nodes are down, drained, reserved or powered down, or a GPU-required check runs on a cluster without GPU nodes.
- After the run completes, the Jobs Controller may apply success/failure reactions (see [Reactions fields (spec)](#reactions-fields-spec)); affected nodes come from Slurm’s `GetNodeList()`.

#### Slurm job submission modes
- **Default** — One Slurm batch per run.
- **eachWorkerJobs** — Run once per worker using separate Slurm jobs. `maxNumberOfJobs` may be used together with it to test only a random subset of workers per run; all jobs are still submitted at once. To bound how many jobs run at the same time, use a Slurm license (see below).

#### Bounding concurrency with Slurm licenses

A slurmJob check that must not run on too many nodes at once can request a Slurm local license in its
sbatch script. Jobs that cannot get a slot stay PENDING with reason `Licenses` and do not occupy their
node. `gpu-checks` does this because its InfiniBand tests load the fabric:

- `gpu-checks.sh` carries `#SBATCH --licenses=gpu_checks:1` (chart value `slurmJob.gpuChecksLicenses`;
  an empty value disables the request).
- The operator renders `Licenses=gpu_checks:200` into `slurm.conf` on every cluster, so at most 200
  nodes run the check at the same time.

Every worker still gets a job per run, so a run on a large cluster takes about
`ceil(workers / count) x job duration`. The script sets `--deadline=now+8hours`: a job that cannot
start within 8 hours minus its 50-minute time limit is removed by Slurm as DEADLINE and the run ends
as `Error`, so the nodes one run can cover are roughly `count x 7h / job duration` (with 200 slots:
about 11000 at the 7.5-minute jobs measured on H100, about 4000 at 20-minute jobs). Anything still
pending when the next scheduled run starts is cancelled by it, and the superseded run ends as
`Cancelled`. To change the count or add your own licenses, put one `Licenses=` line into the
SlurmCluster `customSlurmConfig`, for example `Licenses=gpu_checks:100,fluent:30`. It is included after
the generated config and Slurm keeps only the last `Licenses=` line, so it must still list `gpu_checks`.

Useful commands: `scontrol show lic gpu_checks` shows the slots in use, and
`squeue --name=<cluster>-gpu-checks -O JobID,State,Reason` shows which jobs wait for one.

#### Slurm partitions (defaults)
There are two partitions by default:
- **main** — used for clients’ jobs.
- **hidden** — hidden partition with the same priority as `main`.

Active checks always use hidden partition for job submission.

If `eachWorkerJobs` is not specified the job is running in the default submission mode.

## Observability

The Active Checks framework integrates with the cluster observability stack.

### Logging
- **K8s jobs** → logs are available from the Pods of the Kubernetes Jobs.
- **Slurm jobs** → logs are written under `/opt/soperator-outputs/local/slurm_jobs/`, node-local on the worker that ran the job, and shipped by the per-node jail-logs collector.
- Other logs (e.g., passive checks) also exist under the broader `/soperator-outputs/` path, but are out of scope for this doc. See [passive-checks.md](passive-checks.md).

### Dashboards
This repository does not expose a separate ActiveCheck-specific metrics surface. Use ActiveCheck status, Kubernetes Job/Pod state, Slurm accounting, and centralized logs for troubleshooting.

## Controllers

Active Checks are primarily managed by three controllers. Together they implement a GitOps-friendly flow:
**ActiveCheck CR → CronJob (1:1) → Jobs → Status & (if Slurm) Reactions**.

### 1. Active Check Controller

**Purpose**
- Watches `ActiveCheck` CRs and reconciles each CR **into exactly one Kubernetes CronJob**.
- Encodes CronJob settings from the CR (`schedule`, `suspend`, `activeDeadlineSeconds`, history limits, `runAfterCreation`).
- Ensures optional script sources are wired (e.g., inline `slurmJobSpec.sbatchScript` via ConfigMap).
- Adds/removes the `slurm.nebius.ai/activecheck-finalizer` to support safe teardown.

**High-level flow**
1. On create/update:
    - Requeues reconciliation until Slurm cluster is available, not in maintenance, and all required checks from `dependsOn` have finished successfully.
    - Render and reconcile the CronJob (and ConfigMap if needed).
    - Optionally trigger an immediate run if `runAfterCreation` is set and no prior transition exists.
    - If `updateStrategy` is `runOnJobSpecChange`, trigger a new run when the rendered Job specification changes, using the freshly rendered template.
2. On delete:
    - Clean up the CronJob and inline-script ConfigMap (if any).
    - Remove the finalizer.

### 2. Active Check Jobs Controller

**Purpose**
- Observes **Jobs** created by CronJobs (K8s and Slurm).
- Aggregates results and **updates status on the owning CRs** (see [Status fields](#status-fields)).
- Applies **reactions** for Slurm runs according to `successReactions` / `failureReactions` (see [Reactions fields (spec)](#reactions-fields-spec)).

**High-level flow**
1. Map each Kubernetes Job back to its owning `ActiveCheck`.
2. **Kubernetes mode**
    - Compute `lastJobStatus` (`Active`, `Complete`, `Failed`, `Suspended`, `Pending`, `Unknown`) and update `k8sJobsStatus`.
    - No reactions applied.
3. **Slurm mode**
    - Parse Slurm job IDs from Kubernetes Job annotations.
    - Query the [Slurm API client](https://github.com/nebius/soperator/blob/main/internal/slurmapi/client.go) for job states from accounting.
    - Aggregate results into `slurmJobsStatus` (run ID/name/status, failed/error jobs with reasons, submit time).
    - Mark the run **Skipped** when the Kubernetes Job has the `slurm-skipped-reason` annotation.
    - If terminal:
        - On **Failed** → apply **failureReactions** (e.g., drain/comment).
        - On **Complete** → apply **successReactions** (e.g., comment updates).
    - Requeue while jobs are in progress.
4. Patch Job annotations with a “final state” timestamp to avoid reprocessing.

**Error handling & GC (high level)**
- Requeues on transient errors (API reads/patches).
- Job history is pruned by CronJob’s `successfulJobsHistoryLimit` / `failedJobsHistoryLimit`.

### 3. Slurm Nodes Controller

**Purpose**
- Watches Slurm nodes, focusing on drained workers.
- Sets `HardwareIssuesSuspected` on the corresponding Kubernetes nodes for workers drained with health-check reason prefixes, so that the platform reports the host with Compute `SetUnhealthy` and replaces the node. Soperator keeps the node cordoned until then and does not delete it itself.

**High-level flow**
1. Periodically list Slurm nodes and filter **drained** nodes with well-known health check reasons.
2. For `[node_problem]` health check failures:
    - Set `HardwareIssuesSuspected` **when node replacement is enabled**; otherwise no-op.

## Roadmap & Limitations

### Current limitations
- **No retries for active checks**: generated Jobs use `backoffLimit: 0`; if a run fails, dependent checks won’t proceed until manual intervention or a later successful run.
- **Job history pruning**: limited to CronJob’s `successfulJobsHistoryLimit` and `failedJobsHistoryLimit`; no long-term archival.
