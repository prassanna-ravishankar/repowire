// Writes src/gen/build.js: the commit this Worker is built from, which
// /health reports (#1501). Run by wrangler's build step before every deploy
// and dev, and by the tests. A deploy ships this Worker's source and the
// dashboard built from web/ (wrangler.jsonc assets), so uncommitted changes in
// either, untracked files included (ignored build output is not), still stamp
// HEAD but say dirty; no git, or no HEAD, is "unknown",
// never an empty value. src/gen/build.d.ts types it for tsc without a build.
import { execFileSync } from "node:child_process";
import { mkdirSync, writeFileSync } from "node:fs";

const git = (...args) => execFileSync("git", args, { cwd: import.meta.dirname, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] }).trim();
let commit = "unknown";
let dirty = false;
try {
	commit = git("rev-parse", "--verify", "HEAD");
	dirty = git("status", "--porcelain", "--", ".", "../web") !== "";
} catch {
	commit = "unknown";
}
mkdirSync(new URL("src/gen/", import.meta.url), { recursive: true });
writeFileSync(new URL("src/gen/build.js", import.meta.url), `export const commit = ${JSON.stringify(commit)};\nexport const dirty = ${dirty};\n`);
