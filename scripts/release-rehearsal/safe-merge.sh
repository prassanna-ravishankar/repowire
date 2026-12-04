#!/usr/bin/env bash
# Proposed replacement; no shared installation until independent review.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec python3 "scripts/release-rehearsal/safe_merge.py" "$@"
