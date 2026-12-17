#!/usr/bin/env bash
# Turns off a booted simulator's services the UI tests never use, then
# reboots it so they stay off. The hosted macOS runner has 7 GB; a fresh
# iPhone simulator on iOS 26.5 kept about 2.6 GB in 199 processes 90 s after
# boot (4 GB at first boot), much of it wallpaper and widget extensions, Siri,
# Health, Mail and News. Trimmed: about 1.8 GB in 143 processes. CI's swap
# grew to about 700 MB over a full run before the trim (run 49662124179).
#
# Usage: trim-simulator.sh <udid>. Each label is a launchd job in the
# simulator's user domain; `launchctl disable` keeps it off across a reboot.
# A label a runtime lacks is harmless: disable records it all the same. After
# the reboot the wallpaper host must be gone, or the trim did nothing (a new
# runtime that moved the jobs to another domain): that fails here, loudly.
#
# A service another one still calls must stay on: with sleepd off,
# mobiletimerd and SpringBoard retried its lookup in a tight loop, about
# 700,000 log lines in 20 s and 3.5 cores at idle, which starved CI's tests.
# So the simulator must also be quiet after the reboot: past the bound below,
# it fails naming the loudest processes. Trimmed and at rest, a simulator
# logged about 9,000 lines in 20 s; with the sleepd loop, about 350,000.
set -euo pipefail

udid=${1:?usage: trim-simulator.sh <udid>}
labels=(
  # Wallpaper (poster) and widget hosts, and the extensions they launch.
  com.apple.PosterBoard
  com.apple.chronod
  # Health and Fitness (not sleepd: see above).
  com.apple.healthd com.apple.healthappd com.apple.fitnesscoachingd com.apple.fitnessintelligenced
  # Siri.
  com.apple.assistantd com.apple.assistant_service com.apple.assistant_cdmd com.apple.siri.context.service
  com.apple.siriactionsd com.apple.siriknowledged com.apple.siriinferenced com.apple.sirittsd
  # Mail, News, App Store engagement, Screen Time, Family, photo analysis, Weather.
  com.apple.email.maild com.apple.icloudmailagent com.apple.newsd com.apple.amsengagementd
  com.apple.ScreenTimeAgent com.apple.familycircled com.apple.photoanalysisd com.apple.weatherd
)
uid=$(xcrun simctl spawn "$udid" launchctl manageruid)
for label in "${labels[@]}"; do
  xcrun simctl spawn "$udid" launchctl disable "user/$uid/$label"
done
xcrun simctl shutdown "$udid"
xcrun simctl boot "$udid"
xcrun simctl bootstatus "$udid" -b > /dev/null
# Not loaded at all prints an error: that is off too.
poster=$(xcrun simctl spawn "$udid" launchctl print "user/$uid/com.apple.PosterBoard" 2> /dev/null || true)
if grep -q "state = running" <<< "$poster"; then
  echo "trim-simulator: PosterBoard still runs after the reboot; the trim did not take" >&2
  exit 1
fi
# Settled first: the boot itself logs a burst.
sleep 30
log=$(mktemp)
xcrun simctl spawn "$udid" log show --last 20s --style compact > "$log"
lines=$(wc -l < "$log" | tr -d ' ')
if [ "$lines" -gt 50000 ]; then
  echo "trim-simulator: the simulator logged $lines lines in 20 s at rest, past 50000; a service it needs may be off. Loudest:" >&2
  awk '{ sub(/\[.*/, "", $4); print $4 }' "$log" | sort | uniq -c | sort -rn | head -3 >&2
  rm -f "$log"
  exit 1
fi
rm -f "$log"
echo "Simulator trimmed: ${#labels[@]} services off, $lines log lines in 20 s at rest"
