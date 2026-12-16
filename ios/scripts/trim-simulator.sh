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
set -euo pipefail

udid=${1:?usage: trim-simulator.sh <udid>}
labels=(
  # Wallpaper (poster) and widget hosts, and the extensions they launch.
  com.apple.PosterBoard
  com.apple.chronod
  # Health, Fitness, Sleep.
  com.apple.healthd com.apple.healthappd com.apple.fitnesscoachingd com.apple.fitnessintelligenced com.apple.sleepd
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
if xcrun simctl spawn "$udid" launchctl print "user/$uid/com.apple.PosterBoard" 2> /dev/null | grep -q "state = running"; then
  echo "trim-simulator: PosterBoard still runs after the reboot; the trim did not take" >&2
  exit 1
fi
echo "Simulator trimmed: ${#labels[@]} services off"
