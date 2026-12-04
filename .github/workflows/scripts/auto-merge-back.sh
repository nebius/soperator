#!/bin/bash

set -e          # Exit on error
set -u          # Exit on undefined variable
set -o pipefail # Exit on pipe failure

# Auto Merge-Back Workflow Script
# Creates pull requests to merge changes from release branches to the next
# release branch in version order, or to main if there is no newer release branch.
#
# For example, with branches soperator-release-2.0 and soperator-release-3.0:
#   soperator-release-2.0 -> soperator-release-3.0 -> main
#
# GitHub provides these environment variables automatically:
# - GITHUB_SHA: The commit SHA that triggered the workflow
# - GITHUB_REF_NAME: The branch name (e.g., "soperator-release-1.21")
# - GITHUB_REPOSITORY: The repository name (e.g., "nebius/soperator")
# - GITHUB_ACTOR: The user who triggered the workflow
#
# The workflow provides:
# - GH_TOKEN: GITHUB_TOKEN, used for everything except opening the PR
# - CI_BOT_TOKEN: The bot account token that opens the PR. GitHub starts
#   no workflows for a PR opened with GITHUB_TOKEN.

# Global variables
declare COMMIT_SHA
declare COMMIT_SHORT_SHA
declare COMMIT_MESSAGE
declare COMMIT_AUTHOR_NAME
declare COMMIT_AUTHOR_EMAIL
declare RELEASE_BRANCH
declare MERGE_TARGET
declare USERNAME
declare PR_NUMBER
declare PR_TITLE
declare PR_HEAD_REF
declare PR_BODY
declare NEW_BRANCH

get_commit_info() {
    echo "=== Getting commit information ==="

    # Get commit details
    COMMIT_SHA="${GITHUB_SHA}"
    COMMIT_SHORT_SHA="${COMMIT_SHA:0:7}"
    COMMIT_MESSAGE="$(git log -1 --pretty=format:'%s' ${COMMIT_SHA})"
    COMMIT_AUTHOR_NAME="$(git log -1 --pretty=format:'%an' ${COMMIT_SHA})"
    COMMIT_AUTHOR_EMAIL="$(git log -1 --pretty=format:'%ae' ${COMMIT_SHA})"
    RELEASE_BRANCH="${GITHUB_REF_NAME}"

    # Log for debugging
    echo "Commit SHA: ${COMMIT_SHA}"
    echo "Commit Message: ${COMMIT_MESSAGE}"
    echo "Author: ${COMMIT_AUTHOR_NAME} <${COMMIT_AUTHOR_EMAIL}>"
    echo "Release Branch: ${RELEASE_BRANCH}"
}

get_merge_target() {
    echo "=== Determining merge target ==="

    # Fetch release branch refs
    git fetch origin --no-tags --filter=blob:none \
        'refs/heads/soperator-release-*:refs/remotes/origin/soperator-release-*'

    # List all release branches, filter to proper naming, sort by version.
    # grep may return exit code 1 when no branches match, so we suppress it
    # to let the fallback to "main" work under set -e -o pipefail.
    local branches
    branches=$(git branch -r --list 'origin/soperator-release-*' \
        | sed 's|origin/||; s/^[[:space:]]*//' \
        | grep -E '^soperator-release-[0-9]+\.[0-9]+$' \
        || true)
    branches=$(echo "${branches}" | sort -V)

    echo "Found release branches:"
    echo "${branches}"

    # Find the next branch after the current one
    MERGE_TARGET="main"
    local found_current=false
    while IFS= read -r branch; do
        [ -z "${branch}" ] && continue
        if [ "${found_current}" = true ]; then
            MERGE_TARGET="${branch}"
            break
        fi
        if [ "${branch}" = "${RELEASE_BRANCH}" ]; then
            found_current=true
        fi
    done <<< "${branches}"

    echo "Merge target: ${MERGE_TARGET}"
}

get_github_username() {
    echo "=== Finding GitHub username ==="
    echo "Searching for GitHub user with email: ${COMMIT_AUTHOR_EMAIL}"

    USERNAME=""

    # Try to extract username from noreply email format
    if [[ "${COMMIT_AUTHOR_EMAIL}" =~ ^[0-9]+\+(.+)@users\.noreply\.github\.com$ ]]; then
        USERNAME="${BASH_REMATCH[1]}"
        echo "Extracted username from noreply email: ${USERNAME}"
    else
        # Try to get username from recent commits by this author in the repo
        echo "Checking recent commits for author username..."
        USERNAME=$(gh api "repos/${GITHUB_REPOSITORY}/commits?author=${COMMIT_AUTHOR_EMAIL}" \
            --jq '.[0].author.login' 2>/dev/null || echo "")
    fi

    # Fallback to workflow actor if username not found
    if [ -z "${USERNAME}" ]; then
        USERNAME="${GITHUB_ACTOR}"
        echo "Could not determine GitHub username from email, using workflow actor: ${USERNAME}"
    else
        echo "Found GitHub username: ${USERNAME}"
    fi
}

get_pr_info() {
    echo "=== Checking for associated pull request ==="

    # Search for PRs that were merged into this release branch and contain this commit
    local pr_info=$(gh pr list --state merged --base "${RELEASE_BRANCH}" \
        --json number,title,mergeCommit,headRefName,body \
        --jq ".[] | select(.mergeCommit.oid == \"${COMMIT_SHA}\") | {number, title, headRefName, body}" \
        2>/dev/null || echo "")

    if [ -n "${pr_info}" ]; then
        PR_NUMBER=$(echo "${pr_info}" | jq -r '.number')
        PR_TITLE=$(echo "${pr_info}" | jq -r '.title')
        PR_HEAD_REF=$(echo "${pr_info}" | jq -r '.headRefName')
        PR_BODY=$(echo "${pr_info}" | jq -r '.body // ""')
        echo "Found PR #${PR_NUMBER}: ${PR_TITLE}"
        echo "Original branch: ${PR_HEAD_REF}"
    else
        echo "No associated PR found for this commit"
        PR_NUMBER=""
        PR_TITLE=""
        PR_HEAD_REF=""
        PR_BODY=""
    fi
}

get_merge_branch_name() {
    # Use original PR branch name if available, otherwise use release branch with SHA
    if [ -n "${PR_HEAD_REF}" ]; then
        NEW_BRANCH="merge-to-${MERGE_TARGET}-from/pr-${PR_NUMBER}/${PR_HEAD_REF}"
    else
        NEW_BRANCH="merge-to-${MERGE_TARGET}-from/${RELEASE_BRANCH}-${COMMIT_SHORT_SHA}"
    fi
    echo "Merge-back branch: ${NEW_BRANCH}"
}

# Fork PRs are ignored: anyone can open one from a branch with the same name.
find_merge_back_pr() {
    gh pr list --head "${NEW_BRANCH}" --base "${MERGE_TARGET}" --state all \
        --json number,isCrossRepository \
        --jq 'map(select(.isCrossRepository | not)) | .[0].number // empty'
}

create_merge_branch() {
    echo "=== Creating merge-back branch ==="

    # A re-run finds the branch already pushed by the failed attempt, then the push changes nothing
    git checkout -B "${NEW_BRANCH}"
    git push origin "${NEW_BRANCH}"

    echo "Created branch: ${NEW_BRANCH}"
}

create_pull_request() {
    echo "=== Creating pull request ==="

    # Determine PR title
    local pr_title
    if [ -n "${PR_TITLE}" ]; then
        pr_title="Merge to ${MERGE_TARGET}: ${PR_TITLE}"
    else
        pr_title="Merge to ${MERGE_TARGET}: ${COMMIT_MESSAGE}"
    fi
    echo "PR Title: ${pr_title}"

    # Build PR body
    local pr_body
    if [ -n "${PR_NUMBER}" ]; then
        # If we have a PR, use its description
        pr_body="Merge back to \`${MERGE_TARGET}\` of the [Pull Request #${PR_NUMBER}](https://github.com/${GITHUB_REPOSITORY}/pull/${PR_NUMBER}) by @${USERNAME}

# Original PR Description

${PR_BODY}

---

> You cannot skip this merge, but if you really don't want these changes (conflicts or doesn't make sense), just comment \`/revert-last-pr\`, and wait for the revert to come, then merge this PR (even if 0 changes)."
    else
        # Fallback for commits without PRs
        pr_body="Merge back to \`${MERGE_TARGET}\` of commit ${COMMIT_SHORT_SHA} by @${USERNAME}

Commit message:
\`\`\`
${COMMIT_MESSAGE}
\`\`\`

---

> You cannot skip this merge, but if you really don't want these changes (conflicts or doesn't make sense), just comment \`/revert-last-pr\`, and wait for the revert to come, then merge this PR (even if 0 changes)."
    fi

    # Create the PR
    GH_TOKEN="${CI_BOT_TOKEN}" gh pr create \
        --base "${MERGE_TARGET}" \
        --head "${NEW_BRANCH}" \
        --title "${pr_title}" \
        --body "${pr_body}" \
        --assignee "${USERNAME}" \
        --label "ignore-for-release"

    echo "Pull request created successfully"
}

main() {
    # Checked before the branch is pushed, so a missing token leaves no branch without a PR
    if [ -z "${CI_BOT_TOKEN:-}" ]; then
        echo "Error: CI_BOT_TOKEN is not set"
        exit 1
    fi

    get_commit_info
    get_merge_target
    get_github_username
    get_pr_info
    get_merge_branch_name

    # A re-run does nothing after a successful attempt, also when the PR is already merged
    # and its branch deleted. After an attempt that failed to open the PR, it opens the PR.
    local existing_pr
    existing_pr=$(find_merge_back_pr)
    if [ -n "${existing_pr}" ]; then
        echo "Merge-back PR #${existing_pr} already exists, nothing to do"
        exit 0
    fi

    create_merge_branch
    create_pull_request
}
main "$@"
