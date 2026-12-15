#!/usr/bin/env bash
# Refuses unless the selected Xcode is the shipping one: the version in
# Config/shipping-xcode, which the xcode-27 CI job also reads and builds
# with. testflight.sh runs it first, so an Xcode update can never change
# what ships without CI having built it (#1397).
set -euo pipefail
cd "$(dirname "$0")/.."
want=$(tr -d '[:space:]' < Config/shipping-xcode)
have=$(xcodebuild -version | sed -n '1s/^Xcode //p')
if [[ "$have" == "$want" ]]; then
  echo "Xcode $want, the shipping Xcode"
  exit 0
fi
cat >&2 <<MSG
refused: Xcode ${have:-unknown} is selected, but builds ship with Xcode $want
(ios/Config/shipping-xcode), the Xcode the xcode-27 CI job builds.
Either select it:
  sudo xcode-select -s /Applications/Xcode_$want.app   (or DEVELOPER_DIR for one run)
or, once the xcode-27 runner image has Xcode $have, set ios/Config/shipping-xcode
to $have, merge it, and run: gh workflow run ios.yml -f toolchain=xcode-27
MSG
exit 1
