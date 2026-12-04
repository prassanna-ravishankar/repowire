#!/usr/bin/env bash
# One command for the iOS quality gates:
#   1. function     RepowireKit unit tests + FlowTests UI tests on FixtureMesh
#   2. consistency  swift-format lint (style + safety rules) and design-lint
#   3. taste        ScreenshotTour -> build/design-review/index.html, scored
#                   against the rubric in docs/contributing/ios-app.md
# Usage: ios/scripts/check.sh [--fast]   (--fast skips the simulator steps)
set -euo pipefail
cd "$(dirname "$0")/.."

DEVICE="${IOS_SIM_DEVICE:-iPhone 18 Pro}"
OS_SPEC="${IOS_SIM_OS:+,OS=$IOS_SIM_OS}"
# Validation-only harness: never merge this branch. Product and tests must be
# exactly the independently reviewed Jobs head; only test selection differs.
SOURCE=bbe15a5a9329f850a5b4df3ffa625796d293d881
git fetch -q --depth=1 origin "$SOURCE"
git diff --exit-code "$SOURCE" -- Repowire RepowireKit RepowireUITests
echo "Validated app/package/UI-test tree identity against $SOURCE"
OUT=build/design-review
RESULT=build/TestResults.xcresult

step() { printf '\n== %s\n' "$1"; }

step "RepowireKit unit tests"
# The summary, and any failing test with its issue (tail alone hid which).
kit_log=$(mktemp)
status=0
(cd RepowireKit && swift test >"$kit_log" 2>&1) || status=$?
grep -E "✘|recorded an issue|Expectation failed|error:" "$kit_log" | grep -v "^✘ Test run" || true
tail -1 "$kit_log"
rm -f "$kit_log"
[ "$status" -eq 0 ] || exit "$status"

step "swift-format lint"
swift format lint --strict -r Repowire RepowireKit/Sources RepowireKit/Tests RepowireUITests
echo "swift-format: clean"

step "Design lint"
./scripts/design-lint.py

if [[ "${1:-}" == "--fast" ]]; then
  echo "fast mode: skipped build, UI tests, and screenshots"
  exit 0
fi

step "UI tests, accessibility audit, and screenshot tour on $DEVICE"
rm -rf "$RESULT" "$OUT"
xcodebuild test -project Repowire.xcodeproj -scheme Repowire \
  -destination "platform=iOS Simulator,name=$DEVICE$OS_SPEC" \
  -derivedDataPath build/DerivedData -resultBundlePath "$RESULT" \
  -only-testing:RepowireUITests/FlowTests/testJobsShowRecurringResponsibilitiesAndLazyRunDetails \
  -only-testing:RepowireUITests/AccessibilityAuditTests/testJobDetails \
  -only-testing:RepowireUITests/ScreenshotTour/testJobDetails \
  -only-testing:RepowireUITests/ScreenshotTour/testTour \
  2>&1 | grep -E "Test Case .*(passed|failed)|error:|\*\* TEST" || true
xcrun xcresulttool get test-results summary --path "$RESULT" --compact > build/summary.json
# The sheet is built even when a test fails: the screens are the evidence.
tests_ok=0
python3 - build/summary.json <<'PY' || tests_ok=1
import json, sys
s = json.load(open(sys.argv[1]))
print(f"{s['passedTests']} passed, {s['failedTests']} failed, {s['skippedTests']} skipped")
sys.exit(1 if s["failedTests"] or s["result"] != "Passed" else 0)
PY

step "Design review sheet"
mkdir -p "$OUT/raw"
xcrun xcresulttool export attachments --path "$RESULT" --output-path "$OUT/raw" >/dev/null
./scripts/contact-sheet.py "$OUT/raw" "$OUT/index.html"
for variant in light dark largetext; do
  ls "$OUT"/screens/"$variant"--*.png >/dev/null 2>&1 && swift scripts/montage.swift "$OUT/$variant.png" "$OUT"/screens/"$variant"--*.png
done
echo "montages: $OUT/{light,dark,largetext}.png"
exit $tests_ok
