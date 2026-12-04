---
name: npm-package-prefix
description: Assert the intended package directory before npm installs in worktrees.
metadata:
  type: feedback
---

Before `npm ci`, `npm install` or `npm update`, set the tool's working directory
to the intended worktree package (for the dashboard, `web/`). Verify local
`package.json` and `package-lock.json` exist, then assert `npm prefix` equals
that directory. Do not rely on a previous tool call's working directory.

```sh
test -f package.json && test -f package-lock.json
test "$(npm prefix)" = "$(pwd -P)"
```

**Why:** npm walks ancestor directories to find a package. Running `npm ci` at a
repository root without its own manifest can reinstall a shared ancestor's
dependencies; `ci` removes existing module entries before restoring its lockfile.
Untracked package edits and extraneous dependencies may be lost even when the
ancestor manifest and lockfile are unchanged. Stop on a prefix mismatch. Do not
blindly delete or restore shared modules after a mistake; preserve evidence and
assess the footprint first.
