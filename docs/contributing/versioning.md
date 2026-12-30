# Versioning

Repowire is pre-1.0.

- **Patch** (`0.x.Y`): the normal release increment for every change while Repowire is pre-1.0, including new features, schema migrations, and compatibility changes. Stay within the current minor line (for example, `0.23.0` → `0.23.1`).
- **Minor** (`0.X.0`): change the minor line only when the project owner explicitly requests it. Do not infer a minor release from the size of a feature or a schema/compatibility boundary, or delay an otherwise authorized release for that reason.
- `1.0.0` is also an explicit owner decision, never an automatic bump.

The CLI, MCP, and HTTP surfaces prefer additions over breaks. Document any compatibility change and its migration/recovery requirements regardless of the version number. Patch numbering does not waive exact-source review, CI, backup, migration, rollback, or rollout checks.

## Releasing

Bump `Version` in `daemon-go/cli/commands.go`, commit `release: vX.Y.Z`, tag, and push the tag. The `Publish native release` workflow builds the archives, publishes the GitHub Release, and then bumps `Formula/repowire.rb` in the Homebrew tap (`prassanna-ravishankar/homebrew-repowire`) from the release's `checksums.txt`, pushing straight to the tap's `main`. That last job authenticates with the `HOMEBREW_TAP_DEPLOY_KEY` repository secret: the private half of a deploy key with write access on the tap repository. Without it the release still publishes and the job fails loudly, leaving Homebrew users on the previous version.

The docs site tracks the released binary. The `Docs` workflow builds release tags and only deploys them when the repository variable `SITES_DEPLOY_ENABLED` is `true`. Pull requests run the strict build. Changes merged to main ship with the next release.

Only rerun `Docs` on a tag containing `deploy/sites`. Earlier tags, including `v0.24.4`, contain retired Google deployment jobs. For those tags or when automatic deployment is disabled, build the release separately and follow the manual procedure in `deploy/sites/README.md` on main.
