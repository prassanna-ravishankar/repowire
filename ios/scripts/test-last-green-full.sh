#!/usr/bin/env bash
# Pins last-green-full.sh's choice on main's real run shapes, newest first.
# Only a run whose full job ran steps and passed counts: GitHub reports a full
# job no runner took as "failure" or "cancelled" with no steps (2026-12-16),
# and a night the gate skipped as a green run whose full job never ran.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
skipped="github.event_name == 'pull_request' && 'pr' || github.event_name == 'push' && 'smoke' || 'full'"
runs=$(jq -n --arg skipped "$skipped" '[
  {databaseId: 7, headSha: "skipped-night", displayTitle: "iOS full check", conclusion: "success",
   jobs: [{name: "changed", conclusion: "success", steps: 3}, {name: $skipped, conclusion: "skipped", steps: 0}]},
  {databaseId: 6, headSha: "smoke", displayTitle: "iOS smoke check", conclusion: "success",
   jobs: [{name: "smoke", conclusion: "success", steps: 10}]},
  {databaseId: 5, headSha: "missed-as-failure", displayTitle: "iOS full check", conclusion: "failure",
   jobs: [{name: "full", conclusion: "cancelled", steps: 0}]},
  {databaseId: 4, headSha: "missed-as-cancelled", displayTitle: "iOS full check", conclusion: "cancelled",
   jobs: [{name: "full", conclusion: "cancelled", steps: 0}]},
  {databaseId: 3, headSha: "red", displayTitle: "iOS full check", conclusion: "failure",
   jobs: [{name: "full", conclusion: "failure", steps: 12}]},
  {databaseId: 2, headSha: "green", displayTitle: "iOS full check", conclusion: "success",
   jobs: [{name: "full", conclusion: "success", steps: 10}]},
  {databaseId: 1, headSha: "older-green", displayTitle: "iOS full check", conclusion: "success",
   jobs: [{name: "full", conclusion: "success", steps: 10}]}
]')
got=$("$here/last-green-full.sh" --pick <<< "$runs")
[ "$got" = "green 2" ] || { echo "last-green-full: picked \"$got\", expected \"green 2\"" >&2; exit 1; }
none=$("$here/last-green-full.sh" --pick <<< "$(jq '[.[] | select(.headSha != "green" and .headSha != "older-green")]' <<< "$runs")")
[ -z "$none" ] || { echo "last-green-full: picked \"$none\" with no green run, expected nothing" >&2; exit 1; }
echo "last-green-full: picks the newest full run that ran and passed"
