#!/usr/bin/env bash
# Pins scripts/shipping-xcode.sh, the check testflight.sh makes first (#1397):
# a build ships only from the Xcode named in Config/shipping-xcode, the one
# the xcode-27 CI job builds. A fake xcodebuild on PATH plays each Xcode.
set -uo pipefail
cd "$(dirname "$0")/.."
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cat > "$T/xcodebuild" <<'FAKE'
#!/usr/bin/env bash
printf 'Xcode %s\nBuild version 0A0\n' "$FAKE_XCODE"
FAKE
chmod +x "$T/xcodebuild"
want=$(tr -d '[:space:]' < Config/shipping-xcode)
fail=0
check() { # name fake_version want_exit want_text
  out=$(PATH="$T:$PATH" FAKE_XCODE=$2 ./scripts/shipping-xcode.sh 2>&1); got=$?
  if [[ $got -ne $3 ]] || ! grep -q -- "$4" <<<"$out"; then
    echo "FAIL $1: exit $got (want $3): $out"; fail=1
  else echo "ok   $1"; fi
}
check "the shipping Xcode builds"        "$want"     0 "Xcode $want, the shipping Xcode"
check "a newer Xcode is refused"         "$want.9"   1 "refused"
check "an older Xcode is refused"        "26.6"      1 "refused"
check "the refusal says how to fix it"   "$want.9"   1 "xcode-select -s /Applications/Xcode_$want.app"
exit $fail
