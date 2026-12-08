# Review of the release notes before a release

This review is a task of the stabilization of a major or minor release (`X.Y.0`). It is done in the release branch `soperator-release-X.Y`, on the file `release-notes/<VERSION>.md`. The rules of [SKILL.md](SKILL.md) apply here too. A patch release has no such task: its file is short, and the person who makes the release reads it.

Do the steps in this order. Show the developer what you changed after each step, because they are responsible for the text.

## 1. Read the whole file

Read the file from the start to the end as a reader who administers a cluster.

- The preamble says what the release is about, and it is still true.
- Each change is described once. Merge the texts of one feature that were added by several pull requests.
- The text has no bugs that were added and fixed inside this version, and no changes that were reverted.
- Each ⚠️ sentence about a change where the reader must act, or about an important change, says what to do. A small change of behavior can have the marker without it. The preamble explains the markers that the file uses.
- The language is simple, and the options and commands are named exactly.
- The file has no internal names.
- If a section is too long to read, ask the developer if it should be split into subsections. Do not split it yourself.

## 2. Check the "Component versions" table

An `X.Y.0` version is developed for a long time, and the previous line gets new patches during this time. So the table can be outdated.

- The first version column is the latest public release of the previous line at this moment. Find its tag with `git ls-remote --tags origin`, and update the column title and the values.
- Check each row against the code at this tag and at the head of the release branch. Component versions are in `Makefile`, in the image build files under `images/`, in the values and dependencies of the charts under `helm/`, and in `go.mod`.
- Add the rows for components that changed and are missing. Remove the rows where both columns are now equal.

## 3. Change relative links to full links

Text that was written in `main` has relative links to the documentation, and they do not work in a GitHub release. Change each of them to a full link to the release branch: `../docs/topology.md` becomes `https://github.com/nebius/soperator/blob/soperator-release-X.Y/docs/topology.md`.

```bash
grep -n -o '](\.\.[^)]*)' release-notes/<VERSION>.md
```

After the change this command finds nothing. Check that the file of each link exists in the release branch, and the anchor too if the link has one. Links to the Terraform recipe point to the same release branch of `nebius/nebius-solutions-library`.

## 4. Find the Soperator changes that are not described

A pull request can be merged without release notes: by mistake, or with a `no-release-notes` label that was set wrongly. This step finds such changes.

1. List the pull requests that are in this version and not in the previous release branch. `<previous>` is the release branch of the previous line, for example `soperator-release-5.0` for the version 5.1.0. `<current>` is the release branch of this version, or `main` if the branch is not created yet.

   ```bash
   git fetch origin <previous> <current>
   git log --merges --format='%h %s: %b' origin/<previous>..origin/<current> | grep -E '^[0-9a-f]+ Merge pull request #[0-9]+ from ' | grep -v -E ' from [^ ]+/merge-to-'
   ```

   Each line has the merge commit, the number, the branch and the title of one pull request. The list has the pull requests into `main` that were merged after the previous release branch was created, and the pull requests into the release branch of this version. The last `grep` removes the forward merge pull requests, because their branch names start with `merge-to-`. Do not filter by the `ignore-for-release` label: people also set it on normal pull requests.

   The command compares with a branch and not with a tag, so it also works when the previous line has no release yet. The changes that came from the previous release branch with a forward merge are not in the list: they belong to the release notes of that line. If some of them are not released there yet and this version can be released first, tell the developer. `git log <latest tag of the previous line>..origin/<previous>` shows them.

2. Skip the pull requests that changed the release notes. Their text is already in the file.

   ```bash
   git diff --quiet <commit>^1 <commit> -- release-notes/ || echo "changed the release notes"
   ```

3. For each of the others, decide from the title if the change needs release notes, by the rules of section 1 of [SKILL.md](SKILL.md). Most of them are tests, CI and refactoring. If the title is not enough, look at the pull request with `gh pr view <number>` or at its changes with `git diff --stat <commit>^1 <commit>`.
4. Check that each change that needs release notes is described in the file. Add the missing ones into the sections of their areas.

Show the developer the changes that you added and the pull requests that you were not sure about.

## 5. Review the changes of the Terraform recipe

Changes of the recipe are described during development only when the developer or the agent remembered it. This step finds the rest. It needs a checkout of `nebius/nebius-solutions-library`.

1. Find the tag of the previous release of the recipe. The tags look like `soperator-v5.0.1-2`, and the last number grows when only the recipe is released again. Take the latest tag of the version that the "Component versions" table compares with.
2. List the changes of the `soperator` folder since this tag:

   ```bash
   git log --first-parent --format='%h %s' <tag>..origin/soperator-release-X.Y -- soperator/
   git diff <tag>..origin/soperator-release-X.Y -- soperator/installations/example/variables.tf soperator/installations/example/terraform.tfvars
   ```

3. For each change, decide if the person who runs Terraform notices it: new, removed or renamed variables, changed defaults, new resources, and changes in how new clusters are set up.
4. Add the changes that are missing in the file, into the section of their area. Use 🔧 for how the recipe sets up new clusters. Skip the changes that are already described in the file of a released version.

## 6. Add links to the important pull requests

During development the text gets no links to pull requests. Add them now, from the history of the file.

1. List the pull requests that changed the file. The number is in the subject of each commit.

   ```bash
   git log --first-parent --follow --format='%h %s' -- release-notes/<VERSION>.md
   ```

2. For each of them, see which text it added or changed:

   ```bash
   git diff <commit>^1 <commit> -- release-notes/<VERSION>.md
   ```

3. Link the important ones: new features, ⚠️ changes, and fixes that a reader may want to look at. Do not link every pull request, because the full list is already below the release notes in the GitHub release.

The link goes at the end of the sentence, in this form: `([#1234](https://github.com/nebius/soperator/pull/1234))`. If one feature was made by several pull requests, put them into the same brackets. A pull request of the recipe is linked as `[nebius-solutions-library#1234](https://github.com/nebius/nebius-solutions-library/pull/1234)`. If the commit is a forward merge, link the original pull request, not the forward merge. Keep the links that are already in the file.

## 7. Final checks

- Each paragraph and each list item is on one line, see section 3 of [SKILL.md](SKILL.md).
- `wc -m release-notes/<VERSION>.md` is under 62 500.
- Lists and tables are intact in the rendered file.

Then tell the developer what you changed in each step and what you were not sure about.
