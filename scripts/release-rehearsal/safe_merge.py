"""Merge only the explicitly reviewed PR head. No local checkout mutation."""
import argparse
import json
import re
import subprocess

REPO = "prassanna-ravishankar/repowire"
RELAY = re.compile(r"^(daemon-go/relayserver/|daemon-go/proto/|daemon-go/main\.go$|daemon-go/go\.(mod|sum)$|Dockerfile$|\.dockerignore$|charts/repowire-relay/|\.github/workflows/relay\.yml$)")


def gh(*args):
    return subprocess.check_output(["gh", *args, "-R", REPO], text=True)


def view(pr):
    return json.loads(gh("pr", "view", pr, "--json", "headRefOid,state,mergeCommit,files,statusCheckRollup"))


def verify_tree(pr, expected, commit):
    subprocess.check_call(["git", "fetch", "origin", f"refs/pull/{pr}/head", commit])
    def git(*args):
        return subprocess.check_output(["git", *args], text=True).strip()
    parent = git("rev-parse", commit + "^")
    expected_tree = git("merge-tree", "--write-tree", parent, expected).splitlines()[0]
    if git("rev-parse", commit + "^{tree}") != expected_tree:
        raise RuntimeError("Squash commit tree differs from reviewed head merged onto its actual parent")


def merge(pr, expected, relay_ok=False):
    before = view(pr)
    if before["state"] != "OPEN" or before["headRefOid"] != expected:
        raise RuntimeError("PR is not open at the expected reviewed SHA")
    checks = before["statusCheckRollup"]
    if not checks:
        raise RuntimeError("No checks on expected SHA")
    for check in checks:
        if check.get("__typename") == "CheckRun":
            passed = check.get("status") == "COMPLETED" and check.get("conclusion") in ("SUCCESS", "SKIPPED")
        else:
            passed = check.get("state") == "SUCCESS"
        if not passed:
            raise RuntimeError("Non-passing check on expected SHA: " + check.get("name", check.get("context", "unknown")))
    if any(RELAY.search(f["path"]) for f in before["files"]) and not relay_ok:
        raise RuntimeError("Relay paths require orchestrator sequencing and --relay-ok")
    if view(pr)["headRefOid"] != expected:
        raise RuntimeError("Head changed after checks")
    # check_output propagates any merge failure, including stderr; no pipeline.
    gh("pr", "merge", pr, "--squash", "--delete-branch", "--match-head-commit", expected)
    after = view(pr)
    commit = (after.get("mergeCommit") or {}).get("oid")
    if after["state"] != "MERGED" or after["headRefOid"] != expected or not commit:
        raise RuntimeError("Merge result does not match reviewed head")
    # GitHub records a squash commit on base, distinct from expected head.
    result = json.loads(subprocess.check_output(["gh", "api", f"repos/{REPO}/pulls/{pr}"], text=True))
    if not result.get("merged") or result.get("head", {}).get("sha") != expected or result.get("merge_commit_sha") != commit:
        raise RuntimeError("REST merge result disagrees with reviewed head/merge commit")
    verify_tree(pr, expected, commit)
    return commit


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("pr")
    p.add_argument("expected_sha")
    p.add_argument("--relay-ok", action="store_true")
    a = p.parse_args()
    if not re.fullmatch(r"[0-9a-f]{40}", a.expected_sha):
        p.error("expected_sha must be the full independently reviewed SHA")
    print(merge(a.pr, a.expected_sha, a.relay_ok))
