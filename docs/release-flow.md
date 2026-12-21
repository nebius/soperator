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
- PRs targeting release branches must follow the [patch compatibility rules](patch-compatibility.md).
- Wait for automatic merge-back PR (targets the next release branch, or `main` if none)
- Ensure each merge-back PR in the chain is merged without conflicts, resolve conflicts if needed

## Release Tracking Issue

To start a release:

1. Create a release tracking issue using the [Release Process Issue Template](../.github/ISSUE_TEMPLATE/release.md)
2. Fill in the target version in the required format (MAJOR.MINOR.PATCH, e.g., 1.99.0)
3. Follow the issue checklist step by step to complete the release
