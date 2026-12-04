"""Bind a built binary to schema and exact state implementation from its source.
Run only in the clean source revision used to build that binary. The conservative
state fingerprint includes every production Go file in state/, not test files.
"""
import hashlib
import json
import pathlib
import subprocess
import sys


def digest(path):
    return hashlib.sha256(pathlib.Path(path).read_bytes()).hexdigest()


def create(root, binary):
    root = pathlib.Path(root).resolve()
    if subprocess.check_output(["git", "-C", str(root), "status", "--porcelain", "--untracked-files=no"], text=True).strip():
        raise RuntimeError("Source checkout must be clean")
    files = sorted((root / "daemon-go/state").glob("*.go"))
    h = hashlib.sha256()
    for f in files:
        if not f.name.endswith("_test.go"):
            h.update(f.name.encode() + b"\0" + f.read_bytes() + b"\0")
    store = (root / "daemon-go/state/store.go").read_text()
    import re
    schema = int(re.search(r"const SchemaVersion = (\d+)", store)[1])
    return dict(schema=schema, state_fingerprint=h.hexdigest(), binary_sha256=digest(binary),
                source_sha=subprocess.check_output(["git", "-C", str(root), "rev-parse", "HEAD"], text=True).strip())


if __name__ == "__main__":
    print(json.dumps(create(sys.argv[1], sys.argv[2]), indent=2))
