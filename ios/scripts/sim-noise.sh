#!/usr/bin/env bash
# Measurement branch only: 20 s of a simulator's log, the loudest processes,
# and the loudest process's commonest messages.
set -eu  # no pipefail: head closes the pipe early
udid=$1; tag=$2
log=$(mktemp)
xcrun simctl spawn "$udid" log show --last 20s --style compact > "$log"
echo "NOISE $tag: $(wc -l < "$log" | tr -d ' ') lines in 20 s"
awk '{ sub(/\[.*/, "", $4); print $4 }' "$log" | sort | uniq -c | sort -rn | head -6
top=$(awk '{ sub(/\[.*/, "", $4); print $4 }' "$log" | sort | uniq -c | sort -rn | awk 'NR==1{print $2}')
echo "NOISE $tag: $top's commonest messages"
grep " $top\[" "$log" | cut -d' ' -f5- | sed -E 's/0x[0-9a-f]+/X/g; s/[0-9]+/N/g' | sort | uniq -c | sort -rn | head -6 | cut -c1-220
rm -f "$log"
