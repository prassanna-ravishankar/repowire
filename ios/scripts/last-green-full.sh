#!/usr/bin/env bash
# Prints "<sha> <run id>" for main's newest full run that tested the code and
# passed, or nothing. The nightly's `changed` job compares HEAD with it.
#
# A run's conclusion is not enough: GitHub reports a full job no runner took
# as "failure" or "cancelled" with no steps, and a night the gate skipped as a
# green run whose full job never ran (2026-12-16). Only the full job's own
# steps and conclusion say it tested the code.
#
# Usage: last-green-full.sh            asks GitHub (GH_TOKEN, GITHUB_REPOSITORY)
#        last-green-full.sh --pick     reads runs as JSON on stdin, each with
#                                      its jobs: the choice alone, for its test
set -euo pipefail

pick='first(.[] | select(.displayTitle == "iOS full check" and .conclusion == "success")
  | select(any(.jobs[]; .name == "full" and .conclusion == "success" and .steps > 0)))
  | "\(.headSha) \(.databaseId)"'

if [ "${1:-}" = --pick ]; then
  jq -r "$pick"
  exit
fi

repo=${GITHUB_REPOSITORY:?}
# Newest first; each green candidate's jobs are read until one tested the code.
candidates=$(gh run list -R "$repo" --workflow ios.yml --branch main --limit 100 \
  --json databaseId,headSha,displayTitle,conclusion \
  -q '.[] | select(.displayTitle == "iOS full check" and .conclusion == "success") | "\(.databaseId) \(.headSha)"')
while read -r id sha; do
  [ -n "$id" ] || continue
  jobs=$(gh api "repos/$repo/actions/runs/$id/jobs" -q '[.jobs[] | {name, conclusion, steps: (.steps | length)}]')
  found=$(jq -r "$pick" <<< "[{\"databaseId\": $id, \"headSha\": \"$sha\", \"displayTitle\": \"iOS full check\", \"conclusion\": \"success\", \"jobs\": $jobs}]")
  if [ -n "$found" ]; then
    echo "$found"
    exit 0
  fi
done <<< "$candidates"
