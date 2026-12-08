# Versioning

Repowire is pre-1.0.

- **Patch** (`0.x.Y`): the normal release increment for every change while Repowire is pre-1.0, including new features, schema migrations, and compatibility changes. Stay within the current minor line (for example, `0.23.0` → `0.23.1`).
- **Minor** (`0.X.0`): change the minor line only when the project owner explicitly requests it. Do not infer a minor release from the size of a feature or a schema/compatibility boundary, or delay an otherwise authorized release for that reason.
- `1.0.0` is also an explicit owner decision, never an automatic bump.

The CLI, MCP, and HTTP surfaces prefer additions over breaks. Document any compatibility change and its migration/recovery requirements regardless of the version number. Patch numbering does not waive exact-source review, CI, backup, migration, rollback, or rollout checks.

## Releasing

Bump `Version` in `daemon-go/cli/commands.go` and `version` in `.claude-plugin/plugin.json` together (a test fails when they differ, and Claude Code offers plugin users an update only when that version changes), commit `release: vX.Y.Z`, tag, and push the tag. The `Publish native release` workflow builds the archives, publishes the GitHub Release, and then bumps `Formula/repowire.rb` in the Homebrew tap (`prassanna-ravishankar/homebrew-repowire`) from the release's `checksums.txt`, pushing straight to the tap's `main`. That last job authenticates with the `HOMEBREW_TAP_DEPLOY_KEY` repository secret: the private half of a deploy key with write access on the tap repository. Without it the release still publishes and the job fails loudly, leaving Homebrew users on the previous version.

The docs site describes the released binary, not `main`. The `Docs` workflow deploys it when a `v*` tag is pushed, building from that tag; merging to `main` deploys nothing, and pull requests only run the strict build. Docs changes merged since the last release go live with the next tag. To redeploy a release (for example after a failed deploy), run the `Docs` workflow by hand on its tag, not on `main`.
