# Patch compatibility

For a patch, review the cumulative changes since the latest published release in the same `MAJOR.MINOR` line.

## What CI checks

The [Patch policy workflow](../.github/workflows/patch_policy.yml) runs on PRs to `main` and
`soperator-release-MAJOR.MINOR`, excluding `4.0` and `4.1`. The `skip-patch-validation` label bypasses both modes.
Removing the label triggers validation again.

On `main` and before the first stable release of a new line, all checks compare the PR merge commit with itself.
This self-validation catches broken inputs, parsers and renderers while allowing breaking changes.

Once the line has a published stable release, CI enforces patch compatibility against the latest stable release on
that line, except for component versions, which use the PR base.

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
