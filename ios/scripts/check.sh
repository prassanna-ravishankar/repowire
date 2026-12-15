#!/usr/bin/env bash
# One command for the iOS quality gates:
#   1. function     RepowireKit unit tests + FlowTests UI tests on FixtureMesh
#   2. consistency  swift-format lint (style + safety rules) and design-lint
#   3. taste        ScreenshotTour -> build/design-review/index.html, scored
#                   against the rubric in docs/contributing/ios-app.md
# Usage: ios/scripts/check.sh --fast | --smoke | --full
#   --fast   package tests (on the Mac) and lint only
#   --smoke  lint, then one xcodebuild on the simulator: the app, the package
#            tests and one UI smoke test, the package compiled once: CI's PR
#            check (~5 min)
#   --full   lint, then the app, the package tests, every UI flow, the accessibility audit and the screenshot
#            tour with its design review sheet: run locally before merging a
#            PR that changes screens, and before any TestFlight build
set -euo pipefail
cd "$(dirname "$0")/.."

# The shipping toolchain's simulator. CI's PR and merge checks set
# IOS_SIM_OS=26.5 IOS_SIM_DEVICE="iPhone 17 Pro" (.github/workflows/ios.yml);
# a TestFlight build gets a --full run on both (docs/contributing/ios-app.md).
DEVICE="${IOS_SIM_DEVICE:-iPhone 17}"
OS_SPEC=",OS=${IOS_SIM_OS:-27.2}"
OUT=build/design-review
RESULT=build/TestResults.xcresult

step() { printf '\n== %s\n' "$1"; }

# A Mac that sleeps mid-run stalls the simulator, and every wait across the
# sleep overruns its budget. A closed lid sleeps whatever holds it awake, so
# rather than guard, say so: one line beside the summary, only for sleeps
# inside this run (pmset's own stamps, compared as text). Silent elsewhere.
slept_since() {
  command -v pmset >/dev/null || return 0
  pmset -g log | awk -v from="$1" -F '\t' '
    { stamp = substr($1, 1, 25); kind = substr($1, 27); sub(/ +$/, "", kind) }
    kind == "Sleep" && stamp >= from {
      n++
      reason = $2; sub(/^[^'\'']*'\''/, "", reason); sub(/'\''.*/, "", reason)
      seen[reason]++
    }
    END {
      if (!n) exit
      for (r in seen) list = list (list ? ", " : "") r (seen[r] > 1 ? " x" seen[r] : "")
      printf "The Mac slept %d time%s during this run (%s): the waits across them overran.\n", n, (n > 1 ? "s" : ""), list
    }' || true
}

step "swift-format lint"
swift format lint --strict -r Repowire RepowireKit/Sources RepowireKit/Tests RepowireUITests
echo "swift-format: clean"

step "Design lint"
./scripts/design-lint.py

step "Shipping Xcode check"
./scripts/test-shipping-xcode.sh

if [[ "${1:-}" == "--fast" ]]; then
  step "RepowireKit unit tests"
  # The summary, and any failing test with its issue (tail alone hid which).
  kit_log=$(mktemp)
  status=0
  (cd RepowireKit && swift test >"$kit_log" 2>&1) || status=$?
  grep -E "✘|recorded an issue|Expectation failed|error:" "$kit_log" | grep -v "^✘ Test run" || true
  tail -1 "$kit_log"
  rm -f "$kit_log"
  exit "$status"
fi

# The scheme runs the package tests (the RepowireKitUnitTests target, built
# from RepowireKit/Tests) beside the UI tests, so the package compiles once
# for both. Which UI tests: the smoke test (the PR check), or all of them.
SELECT=()
case "${1:-}" in
  --smoke)
    SELECT=(-only-testing:RepowireKitUnitTests -only-testing:RepowireUITests/SmokeTests)
    step "Build, package tests and UI smoke test on $DEVICE, iOS ${OS_SPEC#,OS=}" ;;
  --full)
    step "Build, package tests, UI flows, accessibility audit, and screenshot tour on $DEVICE, iOS ${OS_SPEC#,OS=}" ;;
  *)
    echo "usage: scripts/check.sh --fast | --smoke | --full" >&2
    exit 2 ;;
esac
rm -rf "$RESULT" "$OUT"
# Every UI wait's budget is scaled by this (RepowireUITests/UIWait.swift): 1
# on a laptop, 3 on CI's slower hosted runner. xcodebuild hands TEST_RUNNER_
# variables to the test runner without the prefix.
export TEST_RUNNER_UITEST_TIME_SCALE="${UITEST_TIME_SCALE:-1}"
echo "UI wait scale: $TEST_RUNNER_UITEST_TIME_SCALE"
# A stall shows within minutes: each test is killed past its allowance (the
# tour asks for more itself), and every start, finish and build phase prints
# as it happens. A run once sat silent for 54 minutes until the job was killed.
started=$(date '+%Y-%m-%d %H:%M:%S %z')
xcodebuild test -project Repowire.xcodeproj -scheme Repowire \
  -destination "platform=iOS Simulator,name=$DEVICE$OS_SPEC" \
  -derivedDataPath build/DerivedData -resultBundlePath "$RESULT" \
  ${SELECT[@]+"${SELECT[@]}"} \
  -test-timeouts-enabled YES -default-test-execution-time-allowance 300 -maximum-test-execution-time-allowance 1200 \
  2>&1 | grep --line-buffered -E "UIWait|Test Case|Test run with|✘|Test Suite .* started|Testing started|Testing failed|error:|\*\* (TEST|BUILD)" || true
xcrun xcresulttool get test-results summary --path "$RESULT" --compact > build/summary.json
# The sheet is built even when a test fails: the screens are the evidence.
tests_ok=0
python3 - build/summary.json "$RESULT" <<'PY' || tests_ok=1
import json, sys
s = json.load(open(sys.argv[1]))
print(f"{s['passedTests']} passed, {s['failedTests']} failed, {s['skippedTests']} skipped")
# Each failure by name, a timeout's too: its line reads "exceeded", not
# "failed", so a filter on the log missed two hung audits (#1210).
failures = s.get("testFailures", [])
for f in failures:
    print(f"FAILED {f['testIdentifierString']}: {(f.get('failureText') or 'no reason given').splitlines()[0]}")
# Every failure is named, whatever the cause: a count the names don't add up
# to, or a run that didn't pass with none named, stops the check here.
named = len({f["testIdentifierString"] for f in failures})
if named != s["failedTests"] or (s["result"] != "Passed" and not named):
    print(f"UNACCOUNTED: the summary counts {s['failedTests']} failed and its result is {s['result']}, "
          f"but {named} failing tests are named; read {sys.argv[2]}")
    sys.exit(2)
sys.exit(1 if s["failedTests"] or s["result"] != "Passed" else 0)
PY
slept_since "$started"

[[ "${1:-}" == "--full" ]] || exit $tests_ok

step "Design review sheet"
mkdir -p "$OUT/raw"
xcrun xcresulttool export attachments --path "$RESULT" --output-path "$OUT/raw" >/dev/null
./scripts/contact-sheet.py "$OUT/raw" "$OUT/index.html"
for variant in light dark light-largest dark-largest; do
  ls "$OUT"/screens/"$variant"--*.png >/dev/null 2>&1 && swift scripts/montage.swift "$OUT/$variant.png" "$OUT"/screens/"$variant"--*.png
done
echo "montages: $OUT/{light,dark,light-largest,dark-largest}.png"
exit $tests_ok
