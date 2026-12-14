# Patch compatibility

Review the cumulative changes since the latest published release in the same `MAJOR.MINOR` line.

## What CI checks

The Patch policy workflow validates PRs targeting `soperator-release-MAJOR.MINOR` once that line has a published stable
release. It excludes `4.0` and `4.1`. The `skip-patch-validation` label bypasses the workflow's checks, and removing the
label triggers validation again. [Patch policy workflow](../.github/workflows/patch_policy.yml)

- The component check compares `release.yaml` with the PR base. It preserves supported Slurm major/minor lines, exact
  Ubuntu, CUDA, and Pyxis versions, and existing Slurm and jail build combinations. It allows same-line Slurm patch
  replacements and default changes that retain existing support. The build workflow checks manifest consistency,
  including whether the chosen defaults have matching builds.
- The published-release checks protect existing CRD versions, validation, required fields, and storage semantics. They
  allow new CRDs, optional fields, and changed defaults. Helm and Flux checks protect release identities, managed
  namespaces, sources, dependencies, retention settings, and the bootstrap and cluster storage charts.
- The published-release checks also compare NFS resources, bundled Slurm and jail script paths, and Slurm plugin settings
  rendered from predefined configurations. Changes to NFS server settings can produce compatibility warnings.

## What to verify during review

- Preserve running jobs and their progress, queued jobs, accounting state, and persistent data during upgrades,
  restarts, partial rollouts, and retries. Temporary stalls are acceptable when jobs resume automatically.
- When defaults or image pins change, check what existing clusters will actually run. Preserve their Slurm major/minor
  line, Ubuntu release, Slurm plugin behavior, and support for existing CUDA, cuDNN, cuBLAS, and NCCL versions. Review GPU
  driver compatibility and library resolution while old and new workers coexist. Existing workloads must run with their
  current scripts and images.
- Keep existing configuration valid and preserve installed commands and script paths. Limit controller changes to rendered
  pod specs, MariaDB resources, and Slurm configuration or topology. For NFS server changes, verify that existing workloads
  retain access to shared storage and resume after server restarts.
- Run the relevant checks, review their warnings, and test the affected upgrade and recovery paths. When editing
  `release.yaml`, run `make validate-release` and regenerate synced files with `make sync-version-from-scratch UNSTABLE=false`
  when release pins or defaults change.
