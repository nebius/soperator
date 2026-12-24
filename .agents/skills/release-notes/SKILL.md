---
name: release-notes
description: Decide whether a Soperator change needs release notes and write them in the release notes file of the next version. Use it as the last step of every change in this repository, also when nobody asked for release notes - new features and options, changed defaults or behavior, removed options, fixes of bugs that users could see, component version changes, and changes of the Terraform recipe. Also use it when you cherry-pick or revert such a change, resolve a merge conflict in a release notes file, change the Soperator release version, or review the release notes before a release.
---

# Release notes

Soperator release notes are written together with the code. Each version has one file, `release-notes/<VERSION>.md`. The release workflow uses this file as the description of the GitHub release as it is, without any processing, and adds only the list of contributors after it: the authors of the commits that changed the file. So the file must be a correct and readable description of the next release at any moment.

The developer reads the text you write and is responsible for it, in the same way as for the code. Always show them what you added.

To review a file before a release, read [pre-release-review.md](pre-release-review.md). The rest of this file is about a normal change.

## 1. Decide if the change needs release notes

Ask one question: will a person who administers or uses a cluster notice this change, or do they need to do something because of it?

Include:

- new features and new configuration options
- changes of defaults and of behavior, and removed options
- fixes of bugs that could be seen in a released version
- version changes of components, also of infrastructure components. Their versions are often not visible directly, but they matter for debugging and compatibility
- changes of the Terraform recipe, see section 9

Do not include:

- refactoring without a change of behavior
- tests, CI and development tools
- documentation-only changes
- fixes of bugs that were never released, for example a bug that was added and fixed inside the same version

Compare with the last released version, not with the previous commit. If you change something that was added in this same version, the reader never saw the old state. Update the text that describes it, and do not describe the change itself.

If you are not sure, include the change. It is easy to remove text before a release, and it is hard to remember a missing change.

If the change needs no release notes, do not touch the file. Tell the developer that the pull request needs the `no-release-notes` label, and why. Do not set this label yourself: skipping release notes is a decision that a person makes, and a reviewer can disagree with it.

## 2. Find the file

The file is `release-notes/<VERSION>.md`, where `<VERSION>` is the next Soperator version on the pull request’s base branch. Read `versions.soperator` from that branch’s `release.yaml`. For branches without the manifest, read the root `VERSION` file.

If your change bumps the Soperator version, this section does not apply. Read "Soperator version bump" in section 10.

In the commands below, `origin` is the remote of `nebius/soperator`. In a clone of a fork it can have another name, for example `upstream`.

1. Find the base branch. If a pull request exists, it is its base. If the developer named it, use that. Otherwise take `MAJOR.MINOR` from the local Soperator version using the same manifest or marker lookup: the base is `soperator-release-MAJOR.MINOR` if this branch exists on `origin`, and `main` if it does not. Say which base branch you assumed.
2. Set `base` to that branch name. Use the repository’s pinned `bin/yq` (`make yq`) to read the version from the fetched commit. A branch that was created before a version bump still has the old number.

   ```bash
   git fetch origin "$base"
   if git cat-file -e FETCH_HEAD:release.yaml 2>/dev/null; then
     git show FETCH_HEAD:release.yaml | bin/yq -er '.versions.soperator' -
   else
     git show FETCH_HEAD:VERSION
   fi
   ```

3. Check that this version is not released yet. A released version has a tag with the same name.

   ```bash
   git tag --list <VERSION>
   git ls-remote --tags origin refs/tags/<VERSION>
   ```

4. Check that the file exists in the base branch. A file that exists only in your working tree does not count: `make sync-version` creates it when it is missing.

   ```bash
   git cat-file -e origin/<base>:release-notes/<VERSION>.md
   ```

If a command fails because there is no network or the sandbox forbids it, use the local state and tell the developer that you could not check against `origin`.

Stop and tell the developer, without writing anything, in these cases:

- The tag exists. The version is released, and the version bump pull request must be merged first. Text added to a released file is never published.
- The file does not exist in the base branch. It comes with the pull request that bumps the Soperator version, so the version bump is not finished. Do not add the file in a pull request of another change, also when `make sync-version` created it in your working tree. Do not write into the file of another version. Several pull requests that create the same file conflict with each other.

If the file exists in the base branch but not in your branch, your branch is behind. Update it from the base branch, and then write the text.

If your branch already has text in the file of a version that got released in the meantime, move this text to the new file.

## 3. One line per paragraph

Write each paragraph and each list item on one line. Do not break a line inside a paragraph, also when the line becomes very long.

The reason: a GitHub release shows a single newline as a line break. A wrapped paragraph is published as a column of short lines.

Wrong:

```markdown
Login nodes can now scale with the number of SSH sessions.
The number of replicas follows the load between `minReplicas` and `maxReplicas`.
```

Right:

```markdown
Login nodes can now scale with the number of SSH sessions. The number of replicas follows the load between `minReplicas` and `maxReplicas`.
```

Do not reformat the paragraphs that you did not change, also when they have line breaks inside: it makes conflicts with other open pull requests.

## 4. Write the text

The file is a document that a person reads from the start to the end. It is not a log where every pull request adds a line. You can add a sentence, change an existing paragraph, merge two items into one, or move text to another section. If the feature is already described, update that text instead of adding a new one.

- The readers are people who administer one cluster or a fleet of clusters, open source users of Soperator, and developers of Soperator. Say what changed for the reader and what they must do, not how the code changed.
- Use simple language and short sentences. Many readers are not native English speakers.
- Name the exact options, values and commands that changed, in backticks, so that the reader can search for them.
- Keep technical details in the documentation. The release notes say shortly what changed and link to the documentation page. If the page does not exist or is outdated, update it in the same pull request. The documentation can say in which version something appeared or changed, like "available since 6.0", so the release notes do not need to repeat the details.
- Start a sentence with ⚠️ when the change can affect an existing cluster or its configuration. Say what to do when the reader must act, for example change a value before the upgrade, or when the change is important. A small change of behavior needs no such sentence: do not explain how to get the old behavior back only to have an action in the text. This belongs in the documentation.
- Start a sentence with 🔧 when it says how the Nebius Terraform recipe sets up new clusters.
- The preamble of the file explains these two markers. If you use a marker in a file that does not explain it yet, add the explanation to the preamble.
- Do not use commit hashes. Important changes get a link to their pull request, see section 6. Leave the links that are already in the file.
- Do not use internal names: no internal tools, tickets, or customer and cluster names. The file is public.

The file must stay under 120 000 characters, because the description of a GitHub release is limited to 125 000 characters and the list of contributors must fit too. Check with `wc -m` if the file is large.

## 5. Links to the documentation

Relative links do not work in a GitHub release, and nothing rewrites them. Which form to use depends on the version of the file:

- If the branch `soperator-release-MAJOR.MINOR` of this version exists on `origin`, write full links to this branch, like `https://github.com/nebius/soperator/blob/soperator-release-5.0/docs/topology.md`.
- If it does not exist yet, which is the normal case in `main`, write relative links, like `../docs/topology.md`. A full link is not possible there. These links are changed to full links in the review before the release.

```bash
git ls-remote --heads origin soperator-release-<MAJOR.MINOR>
```

## 6. Links to pull requests

An important change has a link to its pull request, so that the reader can look at the details. Link new features, ⚠️ changes, and fixes that a reader may want to look at. Do not link every pull request: a small change needs no link.

The link goes at the end of the sentence, in this form: `([#1234](https://github.com/nebius/soperator/pull/1234))`. If one feature was made by several pull requests, put them into the same brackets. A pull request of the recipe is linked as `[nebius-solutions-library#1234](https://github.com/nebius/nebius-solutions-library/pull/1234)`.

The number is known only after the pull request is created, and the text is usually written before that. So:

- If the pull request of this change already exists, add the link now. `gh pr view --json number,url` shows the pull request of the current branch.
- If it does not exist yet, write the text without the link. Do not guess the number and do not leave a placeholder in the file. Tell the developer to add the link after they create the pull request, see section 12.

The review before the release adds the links that were forgotten, see [pre-release-review.md](pre-release-review.md).

## 7. Structure

`release-notes/5.0.0.md` is the reference for tone and structure. It was written before these rules, so where it differs from them, follow the rules.

Every file starts with a title and a preamble: one paragraph that says what the release is about. Keep the preamble true. If your change is one of the main things of the release, mention it there.

A major or minor version (`X.Y.0`) has sections by product area between the preamble and the table, for example "Slurm", "Network topology", "Jobs and containers", "Login nodes and SSH access", "Workers, NodeSets and power management", "Health checks and node remediation", "Observability", "Installation and Helm". Each section describes the new features, changes and fixes of its area in prose.

- Put your text into the section of its area. If no section fits, add a new section for the area. Do not add generic sections like "Fixes" or "Other changes".
- Subsections are allowed when a section is long. Do not split a section yourself: if a section looks too long to read, ask the developer if it should be split.

A patch version has no sections by default. It is a preamble and a flat list of fixes:

```markdown
# Soperator 5.0.1 release notes

This release fixes two problems of login nodes and updates the health checker.

- Login nodes no longer lose SSH sessions when the login Service is updated.
- SSH from login nodes to workers works again for NodeSets with long names.

## Component versions

| Component | 5.0.0 | 5.0.1 |
| --- | --- | --- |
| Health checker | 1.1.38 | 1.1.39 |
```

## 8. Component versions table

The "Component versions" table is the last part of the file. It exists only if the version of some component changed.

- List only the components whose version changed. Do not repeat components with the same version.
- A new file has no table. The first change of a component version adds the table with one row. Later changes add rows or update the last column.
- The table has two version columns: the version we compare with, and the version of this file. A patch version is compared with the previous patch of the same line. An `X.Y.0` version is compared with the latest public release of the previous line.
- If you change the version of a component, also say in the text what it means for the reader, if it means something.

## 9. Terraform recipe

The Terraform recipe is the `soperator` folder of the `nebius/nebius-solutions-library` repository. It has no release notes of its own. Its changes are described in the same Soperator file.

- When the work has pull requests in both repositories, the Soperator pull request adds the text for both.
- When the change is only in the recipe, tell the developer that it still needs a line in the Soperator release notes.
- Use the Soperator repository’s base-branch version from section 2. The recipe has its own version.
- Name the Terraform variables that changed. Use 🔧 for how the recipe sets up new clusters when it differs from the chart defaults.

## 10. Special cases

Cherry-pick to an older release branch. The change is already in `main` and is described in the file of the next major or minor version. The cherry-pick pull request describes it in the file of the release branch, for example `5.0.2.md`. Later the bot opens a forward merge pull request into the newer branch. In that pull request the text in the file of the newer version must be removed or changed, because the change is not new there anymore. You cannot do this in the cherry-pick pull request, so remind the developer about it.

Revert. If the version is not released yet, the revert also removes the text. If the version is already released, describe the revert in the file of the next version.

Merge conflict in a release notes file. Resolve it in the same way as in code: keep both changes, then read the whole paragraph or list again and fix it so that it is one text. Check that each paragraph is still on one line.

Released files. The file of a released version changes only to fix a mistake, or when the Terraform recipe is released again without a new Soperator version. Such a change does not update the GitHub release, so tell the developer to edit the GitHub release by hand. The pull request gets the `no-release-notes` label, because it does not change the file of the next version.

Soperator version bump. Include the generated `release-notes/<version>.md` in the version-bump PR. When renaming an unreleased version, use `git mv` to rename its notes and update the title before regenerating. Then search the whole repository and the Terraform recipe for the old version and update every mention: the text of the notes, "since X.Y" in `docs/`, E2E version tags and tests. Search for both forms, `X.Y` and `X.Y.0`, and check that the search finds a known mention before you trust an empty result.

## 11. Labels

`no-release-notes`: the pull request needs no text in the release notes file. Use it for tests, CI, refactoring, documentation, and updates of libraries and build tools. A version change of a component that runs in the cluster is not such an update: it needs release notes, see section 1.

A pull request with this label always passes the `Release notes` check. Forward merge pull requests and Dependabot pull requests pass without it. Without the label the check is red until the pull request changes the file of the next version, and also when that version is already released, see section 2. The check sees a version bump in the base branch only after the next push to the pull request, so a green check does not replace section 2.

## 12. Tell the developer

At the end, say:

- which file you changed, and which base branch you assumed
- the text you added or changed, so that they can read it
- or why the change needs no release notes, and that the pull request needs the `no-release-notes` label
- if the text needs a link to the pull request by section 6 and you could not add it: that they must add the link after they create the pull request. Name the sentence, and show the link in the form of section 6 with `<number>` in place of the number, so that they can copy it
- anything else they must do later, for example fix the newer file in a forward merge pull request
