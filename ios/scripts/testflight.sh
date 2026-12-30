#!/usr/bin/env bash
# Archive, sign and upload a build for internal TestFlight testing only.
# Settings come from ios/Config/testflight.env (gitignored; see
# testflight.env.example). DEVELOPMENT_TEAM comes from Config/Local.xcconfig.
# App Store Connect assigns the next build number on upload
# (manageAppVersionAndBuildNumber), so nothing is bumped in the repo.
#
# The distribution key lives in a dedicated keychain whose partition list
# pre-approves codesign, so no keychain prompt appears. Xcode resolves the
# identity through the search list, so that keychain is added for this run
# only and the previous list is restored on exit.
#
# Usage: ios/scripts/testflight.sh
set -euo pipefail
cd "$(dirname "$0")/.."
# Only the shipping Xcode, the one CI's xcode-27 job builds, makes a build.
./scripts/shipping-xcode.sh

ENV_FILE=Config/testflight.env
[[ -f "$ENV_FILE" ]] || { echo "missing $ENV_FILE (copy testflight.env.example)" >&2; exit 1; }
# shellcheck source=/dev/null
source "$ENV_FILE"
: "${ASC_KEY_ID:?}" "${ASC_ISSUER_ID_CMD:?}" "${SIGNING_KEYCHAIN:?}" "${SIGNING_KEYCHAIN_PASS_FILE:?}"
PROFILE="${PROFILE_NAME:-repowire TestFlight}"
KEY="${ASC_KEY_PATH:-$HOME/.appstoreconnect/private_keys/AuthKey_$ASC_KEY_ID.p8}"
TEAM=$(sed -n 's/^DEVELOPMENT_TEAM *= *//p' Config/Local.xcconfig)
BUNDLE_ID=$(sed -n 's/^PRODUCT_BUNDLE_IDENTIFIER *= *//p' Config/Base.xcconfig)
[[ -n "$TEAM" ]] || { echo "DEVELOPMENT_TEAM is not set in Config/Local.xcconfig" >&2; exit 1; }

ISSUER=$(eval "$ASC_ISSUER_ID_CMD")
AUTH=(-allowProvisioningUpdates -authenticationKeyPath "$KEY"
  -authenticationKeyID "$ASC_KEY_ID" -authenticationKeyIssuerID "$ISSUER")

ORIG_KEYCHAINS=()
while IFS= read -r kc; do ORIG_KEYCHAINS+=("$(echo "$kc" | tr -d ' "')"); done \
  < <(security list-keychains -d user)
restore() { security list-keychains -d user -s "${ORIG_KEYCHAINS[@]}"; }
trap restore EXIT
security unlock-keychain -p "$(cat "$SIGNING_KEYCHAIN_PASS_FILE")" "$SIGNING_KEYCHAIN"
security list-keychains -d user -s "${ORIG_KEYCHAINS[@]}" "$SIGNING_KEYCHAIN"
IDENTITY=$(security find-identity -v -p codesigning "$SIGNING_KEYCHAIN" | awk '/Apple Distribution/ {print $2; exit}')
[[ -n "$IDENTITY" ]] || { echo "no Apple Distribution identity in $SIGNING_KEYCHAIN" >&2; exit 1; }

ARCHIVE=build/Repowire.xcarchive
OPTIONS=build/ExportOptions.plist
rm -rf "$ARCHIVE" build/export
mkdir -p build

echo "== archive"
xcodebuild archive -project Repowire.xcodeproj -scheme Repowire -configuration Release \
  -destination 'generic/platform=iOS' -archivePath "$ARCHIVE" \
  CODE_SIGN_STYLE=Manual CODE_SIGN_IDENTITY="$IDENTITY" \
  PROVISIONING_PROFILE_SPECIFIER="$PROFILE" OTHER_CODE_SIGN_FLAGS="--keychain $SIGNING_KEYCHAIN" \
  -quiet

cat > "$OPTIONS" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>method</key><string>app-store-connect</string>
  <key>destination</key><string>upload</string>
  <key>teamID</key><string>$TEAM</string>
  <key>signingStyle</key><string>manual</string>
  <key>signingCertificate</key><string>Apple Distribution</string>
  <key>provisioningProfiles</key>
  <dict><key>$BUNDLE_ID</key><string>$PROFILE</string></dict>
  <key>testFlightInternalTestingOnly</key><true/>
  <key>manageAppVersionAndBuildNumber</key><true/>
  <key>uploadSymbols</key><true/>
</dict>
</plist>
EOF

echo "== export and upload (internal TestFlight only)"
LOG=build/upload.log
if ! xcodebuild -exportArchive -archivePath "$ARCHIVE" -exportOptionsPlist "$OPTIONS" \
  -exportPath build/export "${AUTH[@]}" > "$LOG" 2>&1 || ! grep -q "Upload succeeded" "$LOG"; then
  grep -E "error" "$LOG" | sed "s/$ISSUER/<issuer>/g" >&2
  echo "upload failed; full log in ios/$LOG" >&2
  exit 1
fi
echo "Uploaded. App Store Connect processes it in a few minutes; the Internal group gets it automatically."
