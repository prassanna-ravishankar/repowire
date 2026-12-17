#!/usr/bin/env bash
# Prints "<sha> <run id>" for main's newest full run that tested the code,
# or nothing. The nightly's `changed` job compares HEAD with it.
#
# Usage: last-green-full.sh            asks GitHub (GH_TOKEN, GITHUB_REPOSITORY)
#        last-green-full.sh --pick     reads runs as JSON on stdin, each with
#                                      its jobs: the choice alone, for its test
set -euo pipefail

pick='first(.[] | select(.displayTitle == "iOS full check" and (.conclusion == "success" or .conclusion == "failure"))) | "\(.headSha) \(.databaseId)"'

if [ "${1:-}" = --pick ]; then
  jq -r "$pick"
  exit
fi

repo=${GITHUB_REPOSITORY:?}
gh run list -R "$repo" --workflow ios.yml --branch main --limit 100 \
  --json databaseId,headSha,displayTitle,conclusion | jq -r "$pick"
