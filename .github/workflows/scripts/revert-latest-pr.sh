#!/bin/bash
set -euo pipefail

MERGE_PR="$1"
KEEP_DIR="release-notes"
WORKTREE_DIR=""

cleanup() {
  if [ -n "$WORKTREE_DIR" ] && [ -d "$WORKTREE_DIR" ]; then
    echo "Cleaning up worktree..."
    git worktree remove --force "$WORKTREE_DIR"
  fi
}
trap cleanup EXIT

ORIG_PR=$(gh pr view "$MERGE_PR" --json body -q '.body' \
  | sed -n 's/.*Pull Request #\([0-9]*\).*/\1/p')
if [ -z "$ORIG_PR" ]; then
  echo "Error: could not find original PR number in PR #$MERGE_PR body"
  exit 1
fi
echo "Original PR: #$ORIG_PR"

MERGE_SHA=$(gh pr view "$ORIG_PR" --json mergeCommit -q '.mergeCommit.oid')
if [ -z "$MERGE_SHA" ]; then
  echo "Error: PR #$ORIG_PR has no merge commit (not merged yet?)"
  exit 1
fi
echo "Merge commit: ${MERGE_SHA:0:7}"

BRANCH=$(gh pr view "$MERGE_PR" --json headRefName -q '.headRefName')
echo "Branch: $BRANCH"

git fetch origin "$BRANCH"
WORKTREE_DIR=$(mktemp -d)
git worktree add "$WORKTREE_DIR" "origin/$BRANCH"

pushd "$WORKTREE_DIR" > /dev/null
git checkout -B "$BRANCH" "origin/$BRANCH"
git config user.name "github-actions[bot]"
git config user.email "41898282+github-actions[bot]@users.noreply.github.com"
# Merge commits need -m 1 to specify which parent to revert to
PARENT_COUNT=$(git cat-file -p "$MERGE_SHA" | grep -c '^parent ')
REVERT_ARGS=(--no-commit)
if [ "$PARENT_COUNT" -gt 1 ]; then
  echo "Merge commit detected, reverting with -m 1"
  REVERT_ARGS+=(-m 1)
fi
if ! git revert "${REVERT_ARGS[@]}" "$MERGE_SHA"; then
  if [ -z "$(git diff --name-only --diff-filter=U)" ]; then
    echo "Error: could not revert commit ${MERGE_SHA:0:7}"
    exit 1
  fi
  echo "Revert has conflicts, continuing in case they are only under $KEEP_DIR/"
fi

# Release notes of a version describe it in every branch, so changes under
# KEEP_DIR reach newer branches even when the rest of the PR is reverted.
# Restoring KEEP_DIR also resolves revert conflicts in it.
# The check skips branches without KEEP_DIR, where git restore would fail.
KEPT_NOTE=""
if ! git diff --cached --quiet HEAD -- "$KEEP_DIR"; then
  echo "Keeping changes under $KEEP_DIR/"
  git restore --source=HEAD --staged --worktree -- "$KEEP_DIR"
  KEPT_NOTE="Changes under \`$KEEP_DIR/\` are kept."
fi

CONFLICTS=$(git diff --name-only --diff-filter=U)
if [ -n "$CONFLICTS" ]; then
  echo "Error: revert has conflicts outside $KEEP_DIR/:"
  echo "$CONFLICTS"
  exit 1
fi

if git diff --cached --quiet HEAD; then
  echo "Nothing to revert: no changes of PR #$ORIG_PR remain outside $KEEP_DIR/"
  git reset --quiet --hard HEAD
  popd > /dev/null
  gh pr comment "$MERGE_PR" \
    --body "Nothing to revert: no changes of PR #$ORIG_PR (commit ${MERGE_SHA:0:7}) remain outside \`$KEEP_DIR/\`"
  exit 0
fi

if [ -n "$KEPT_NOTE" ]; then
  printf '\n%s\n' "$KEPT_NOTE" >> "$(git rev-parse --git-path MERGE_MSG)"
fi
# Strip drops the "# Conflicts:" lines that git adds to the message
git commit --no-edit --cleanup=strip
popd > /dev/null

git -C "$WORKTREE_DIR" push origin "$BRANCH"

gh pr comment "$MERGE_PR" \
  --body "Reverted changes from PR #$ORIG_PR (commit ${MERGE_SHA:0:7}). $KEPT_NOTE"
echo "Done. Reverted PR #$ORIG_PR on merge-to-main PR #$MERGE_PR"
