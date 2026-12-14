# Release Flow

This document describes the release process for the soperator project at a high level.

## Overview

The release process enables continuous development:

- Development continues on `main` branch during releases
- Dedicated `soperator-release-MAJOR.MINOR` branches for stabilization
- Hotfix releases possible without disrupting ongoing development
- Development and release stabilization are independent

## Repository Structure

Both repositories follow the same structure:
- Development branch: `main`
- Release branches: `soperator-release-MAJOR.MINOR`

## Release versions

For builds that use `release.yaml`, the source branch defines the stable
Soperator version in `versions.soperator` and the stable NFS server version
in `versions.nfsServer`. Unstable builds append a Git SHA suffix at build time.
Use the stable Soperator version for the Git tag and `release-notes/<version>.md`.

## Automatic Merge-Backs

Changes made to release branches are automatically merged forward through the chain of
release branches and eventually to `main`. The workflow detects the next release branch
by version order, so no manual configuration is needed when creating new release branches.

With a single release branch, merges go directly to `main`:

```
                                  fix-1'     fix-2'           bump'
main                   ──●────────●──●─────────●───●─────────●──●──▶ (features + fixes)
                         │           ↑         ↑                ↑
                         │           │         │                │ automatic PRs
                         │           │         │                │ (assigned to author)
soperator-release-1.22   └───────────●─────────●────────────────●─▶  (stabilization)
                         │         fix-1     fix-2            bump
                         └─ branch created
```

With multiple release branches, changes flow through a waterfall chain:

```
main                       ──●────────────────────────────────────●──▶
                             │                                    ↑
                             │                         fix-1''    │
soperator-release-3.0        ├────────────────●────────●──────────●──▶
                             │                ↑        ↑
                             │       fix-1'   │        │
soperator-release-2.0        └───────●────────●────────●─────────────▶
                                   fix-1     fix-2   bump

merge chain: release-2.0 → release-3.0 → main
```

Each push to a release branch triggers the workflow, which creates a PR targeting the
next release branch in version order. When that PR is merged, the push to the target
release branch triggers the workflow again, continuing the chain until `main` is reached.

- GitHub workflow creates merge-back PRs automatically
- PRs assigned to original commit author
- Includes original PR descriptions
- Target is determined dynamically from existing `soperator-release-*` branches

## E2E Testing

E2E tests run automatically every 2 hours on:
- `main` branch
- Current release branch (`soperator-release-*`)

This ensures quality standards for both development and release branches.

## Developer Workflow

### New Features
- New features should go to `main` branch
- They will be included in the next release

### Bug Fixes
- Bug fixes can go to release branches if fixing them there is needed
- Make changes in the release branch via PR
- Wait for automatic merge-back PR (targets the next release branch, or `main` if none)
- Ensure each merge-back PR in the chain is merged without conflicts, resolve conflicts if needed

### Patch releases

Review the cumulative changes since the latest published release in the same `MAJOR.MINOR` line.

#### What CI checks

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

#### What to verify during review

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

## Release Tracking Issue

To start a release:

1. Create a release tracking issue using the [Release Process Issue Template](../.github/ISSUE_TEMPLATE/release.md)
2. Fill in the target version in the required format (MAJOR.MINOR.PATCH, e.g., 1.99.0)
3. Follow the issue checklist step by step to complete the release
