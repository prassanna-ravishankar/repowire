"""Build the directory draft from an explicit file list. Never upload anything."""
import io
import json
from pathlib import Path
import re
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

HERE = Path(__file__).resolve().parent
MCP = HERE.parents[1] / "relay-native/src/mcp"
SKILLS = ("talk-to-agents", "delegate", "cross-agent-plan", "cross-agent-review")
BASE = "https://relay.repowire.io"


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def package():
    files = {path: (HERE / path).read_bytes()
             for path in ("plugin.json", "mcp.json", "assets/logo.png")}
    plugin = json.loads(files["plugin.json"])
    servers = json.loads(files["mcp.json"])["mcpServers"]
    name, version = plugin["name"], plugin["version"]
    require(name == "repowire-remote" and re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version),
            "Check plugin name or version")
    require(servers == {name: {
        "type": "streamable-http", "url": BASE + "/mcp",
        "extensions": {"com.openai": {"auth": {
            "type": "oauth", "client": {"mode": "dcr"},
            "authorizationUrl": BASE + "/oauth/authorize",
            "registrationUrl": BASE + "/oauth/register",
            "tokenUrl": BASE + "/oauth/token",
        }}}
    }}, "Expected one OAuth-only connection without static credentials")
    meta = plugin["extensions"]["com.openai"]
    require("apps" not in plugin and "apps" not in meta, "Public upload must not include app bindings")
    listing = meta["interface"]
    require(listing["developerName"] == plugin["author"]["name"], "Check publisher identity")
    require(0 < len(listing["shortDescription"]) <= 30, "Check subtitle length")
    for field in ("logo", "composerIcon"):
        require(listing[field] == "./assets/logo.png", "Check packaged icon")
    require(meta["publication"].get("countries") == [], "Expected all available countries")
    require(meta["review"].get("commerce") is False, "Expected free launch without commerce")
    cases = meta["review"]["test_cases"]
    require(len(cases["positive"]) >= 5 and len(cases["negative"]) >= 3, "Missing cases")
    tools = json.loads((MCP / "relay-tools.json").read_text())["tools"]
    names = {t["name"] for t in tools}
    for t in tools:
        for hint in ("readOnlyHint", "destructiveHint", "openWorldHint"):
            require(type(t["annotations"].get(hint)) is bool, f"Missing {hint} on {t['name']}")
    for case in cases["positive"]:
        require(set(case["tools_triggered"].split(", ")) <= names, "Unknown tool")
    for skill in SKILLS:
        path = f"skills/{skill}/SKILL.md"
        body = (MCP / path).read_text()
        require(body.startswith(f"---\nname: {skill}\n"), f"Invalid skill {skill}")
        files[path] = body.encode()
    output = io.BytesIO()
    with ZipFile(output, "w") as archive:
        for path, body in sorted(files.items()):
            if path.endswith((".json", ".md")):
                require(not re.search(rb"rw_[A-Za-z0-9_-]{16,}|sk-[A-Za-z0-9_-]{16,}|/Users/|op://|Bearer \S{12,}", body),
                        f"Check private content in {path}")
            entry = ZipInfo(path)
            entry.external_attr = 0o100644 << 16
            archive.writestr(entry, body, compress_type=ZIP_DEFLATED)
    return f"{name}-{version}-draft.zip", output.getvalue()


if __name__ == "__main__":
    filename, content = package()
    dest = HERE / "dist" / filename
    dest.parent.mkdir(exist_ok=True)
    dest.write_bytes(content)
    print(f"Draft only: {dest}")
