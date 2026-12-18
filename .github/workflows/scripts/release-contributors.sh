#!/bin/bash

set -euo pipefail

# Prints the contributors of a release as "@login, @login", most commits first.
# The contributors are the authors of the commits that changed release-notes/<VERSION>.md.
#
# Usage: release-contributors.sh <VERSION>
#
# Needs the full git history of the current branch and GH_TOKEN for the gh CLI.
# Prints nothing when no contributor is found.

VERSION="${1:?usage: release-contributors.sh <VERSION>}"
REPO="${GITHUB_REPOSITORY:-nebius/soperator}"
NOTES_FILE="release-notes/${VERSION}.md"
TAB="$(printf '\t')"

# Prints "<sha><TAB><author email>" for each commit that changed the release notes file.
notes_commits() {
    local paths_list path
    local paths=()

    # The file of the next version can be renamed, for example from 5.1.0.md to 6.0.0.md.
    # --follow finds the old names, but it loses the commits of the branches
    # that still changed an old name after the rename, so the commits are listed by all names.
    paths_list="$(git log --follow --name-only --format= -- "${NOTES_FILE}" | awk 'NF && !seen[$0]++')"
    while IFS= read -r path; do
        if [ -n "${path}" ]; then
            paths+=("${path}")
        fi
    done <<<"${paths_list}"
    if [ "${#paths[@]}" -eq 0 ]; then
        return 0
    fi

    git log --no-merges --format="%H${TAB}%ae" -- "${paths[@]}"
}

# Prints "<login> <account type>" of the account that the author email of the commit is linked to,
# or nothing if it is linked to no account.
linked_account() {
    local sha="$1"
    gh api "repos/${REPO}/commits/${sha}" \
        --jq '.author | select(. != null) | "\(.login) \(.type)"'
}

# Prints "<login> <account type>" of the author of the pull request that brought the commit,
# or nothing if there is none. A forward merge pull request has the same commit,
# it is opened by a bot and later than the original one.
pull_request_author() {
    local sha="$1"
    gh api "repos/${REPO}/commits/${sha}/pulls" \
        --jq '[.[] | select(.user.type != "Bot")] | sort_by(.created_at) | .[0].user | select(. != null) | "\(.login) \(.type)"'
}

# Reads the output of notes_commits and prints the login of the author of each commit.
# An email belongs to one account, so the account is requested once for each email.
# The commits with an email that is linked to no account can come from different people,
# so the pull request is requested for each of them.
commit_logins() {
    local sha email account login type
    local last_email="" linked=""

    sort -t "${TAB}" -k2 | while IFS="${TAB}" read -r sha email; do
        # errexit is off inside a command substitution, so a failed request is handled explicitly
        if [ "${email}" != "${last_email}" ]; then
            last_email="${email}"
            linked="$(linked_account "${sha}")" || exit 1
        fi
        account="${linked}"
        if [ -z "${account}" ]; then
            account="$(pull_request_author "${sha}")" || exit 1
        fi
        if [ -z "${account}" ]; then
            echo "No GitHub account found for the author of commit ${sha}, skipping" >&2
            continue
        fi
        read -r login type <<<"${account}"
        if [ "${type}" = "Bot" ] || [[ "${login}" == *"[bot]" ]]; then
            continue
        fi
        echo "${login}"
    done
}

notes_commits |
    commit_logins |
    sort |
    uniq -c |
    sort -k1,1nr -k2,2f |
    awk '{ printf "%s@%s", (NR > 1 ? ", " : ""), $2 } END { if (NR > 0) print "" }'
