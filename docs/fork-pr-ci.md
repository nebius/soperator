# CI for pull requests from forks

This page is for maintainers with write access to the repository.

GitHub does not give repository secrets to workflows that run for a pull request from a fork. The jobs that need them, such as image builds and everything that depends on the images, cannot run for such a pull request. To get a full CI run, a maintainer reviews the pull request and mirrors it: pushes the reviewed commit to a branch of this repository and opens a draft pull request from that branch.

The mirror pull request has the same head commit as the fork pull request, so the checks of the mirror run also show on the fork pull request. The fork pull request is the one that gets merged. The mirror is never merged, and all discussion stays in the fork pull request.

## What a fork pull request shows without a mirror

The CI run of the fork pull request itself has no secrets. It skips the image builds and everything after them, and reports its final check as `CI (fork, no secrets)`. The jobs that need no secrets, such as lint and tests, run as for any other pull request. Branch protection requires the check named `CI Success`, so the fork pull request shows it as waiting until the mirror run reports it.

For an author who has not contributed to the repository before, GitHub holds this run until a maintainer approves it on the page of the pull request.

## Review before mirroring

Everything that CI executes from the mirrored commit runs with the repository secrets. Read the whole diff before you mirror it, and do not run the code locally. Pay attention to:

- Changes under `.github/`: triggers, permissions, new or unpinned actions, changed steps.
- Changes in anything CI executes: `Makefile`, Dockerfiles, scripts, tests, `go:generate` directives. Look for code that reads environment variables or credentials and for network calls to unknown hosts.
- New or changed dependencies, base images and download URLs.
- Binary files, large generated blobs and changes that do not belong to the purpose of the pull request.

Review again every time the author pushes new commits. A mirror branch never moves by itself, it always points at a commit that a maintainer reviewed.

## With a comment on the pull request

Comment on the fork pull request, with the command on the first line of the comment:

```
/dangerous-mirror <full SHA of the reviewed commit>
```

The "Fork PR Mirror Command" workflow pushes this commit to the branch `fork-pr/1234`, opens the draft mirror pull request and replies with a link to it. The command works only for users with write access to the repository. It stops if the head of the pull request is no longer the commit named in the comment, so commits pushed after your review are never mirrored.

To get the SHA, comment `/dangerous-mirror` alone. Nothing is mirrored: the reply names the head commit of the pull request, says when it was pushed to the fork, and contains the command to copy. Use that command only if you reviewed the pull request after this push, on a page loaded after it. The time is the one GitHub recorded for the push, not the date inside the commit, which the author can set to anything. If your review and the push are close in time, compare the SHA with the commit you reviewed instead. Do the same when the reply says that the push time is unknown, for example because the fork was deleted.

The command refuses a pull request that changes files under `.github/` and lists these files in its reply. After you reviewed them, repeat the command with a flag:

```
/dangerous-mirror <full SHA of the reviewed commit> --allow-ci-changes
```

After the author pushes new commits, review them and comment again with the new SHA. The same branch and the same mirror pull request are updated.

The workflow runs the mirror script described below, taken from the default branch. It does not check out or run the code of the pull request.

## With the script

The script needs only git and push access. All examples use pull request number 1234.

Fetch the pull request and see what has to be reviewed:

```bash
python3 .github/scripts/fork_pr_mirror.py show 1234
```

The output contains the head commit, the changed files with the ones under `.github/` marked, and the `git diff` command for the review.

Mirror the commit you reviewed:

```bash
python3 .github/scripts/fork_pr_mirror.py mirror 1234 --sha <full SHA of the reviewed commit>
```

The script stops if the head of the pull request is no longer the reviewed commit. It also stops if the pull request changes files under `.github/`: after you reviewed them, run the command again with `--allow-ci-changes`. Otherwise it pushes the commit to the branch `fork-pr/1234`. If the GitHub CLI `gh` is installed and logged in, the script also opens the draft mirror pull request. Without `gh` it prints a link that opens the pull request form already filled in. Open it and choose "Create draft pull request" in the button menu.

After the author pushes new commits, run `show` and `mirror` again. The same branch and the same mirror pull request are updated.

The "Fork PR Mirror Cleanup" workflow deletes the mirrors of merged and closed pull requests once a day. To delete them right away, start this workflow by hand or run:

```bash
python3 .github/scripts/fork_pr_mirror.py cleanup
```

This deletes the mirror branches of all merged and closed pull requests. GitHub closes a mirror pull request when its branch is deleted. To withdraw the mirror of a pull request that is still open, run `cleanup 1234 --force`.

With an AI coding agent, the `fork-pr-mirror` skill runs the same steps and helps with the review. The decision to mirror stays with the maintainer.

## By hand

The same with plain git:

```bash
git fetch origin refs/pull/1234/head
git log -1 FETCH_HEAD   # check that this is the commit you reviewed
git push origin <reviewed commit>:refs/heads/fork-pr/1234
```

Then open a draft pull request from `fork-pr/1234` into the base branch of the fork pull request. Give it the title "CI mirror of #1234" and the same labels, and say in the description that it exists only to run CI and that discussion stays in #1234. The mention makes GitHub show a link to the mirror in the fork pull request.

To update the mirror after a new review, repeat the commands with the new commit. Add `--force-with-lease` to the push if the author rewrote the history.

To delete the mirror without waiting for the daily cleanup:

```bash
git push origin --delete fork-pr/1234
```

## Known limits

- CI takes the workflow from the pull request. A pull request that changes `.github/workflows/one_job.yml` can report a green `CI Success` without running the jobs, and a fork pull request can do it without a mirror. The other name of the final check only keeps a fork pull request that was not mirrored from being merged by mistake. Read the changes under `.github/` before you approve a pull request, also when you do not mirror it.
- GitHub does not start the "Build All in one job" workflow for a pull request that conflicts with its base branch, so `CI Success` stays missing while other checks can still appear. This holds for the fork pull request and for the mirror. Ask the author to resolve the conflict, then review and mirror the new commit.

## Notes

- A push over HTTPS with a token needs the `workflow` scope when the commit changes files under `.github/workflows/`. A push over SSH has no such limit.
- To run E2E tests for the mirrored commit, comment `/e2e` on the mirror pull request. The result is reported there.
- Without a mirror pull request, "Run workflow" for "Build All in one job" on the `fork-pr/1234` branch also builds the commit. Use it only as a last resort: it builds the commit as it is, not the result of its merge with the base branch.
