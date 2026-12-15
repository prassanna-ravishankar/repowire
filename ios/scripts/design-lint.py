#!/usr/bin/env python3
"""Design-consistency lint for the iOS app.

Feature code must take color, space, radius, type, and motion from
`Repowire/Design/Theme.swift`, and its copy must follow the Repowire voice
(sentence case, no emoji, no exclamation marks). UI tests wait through
UIWait. Exits non-zero on findings.
Usage: scripts/design-lint.py [paths...]   (default: Repowire/Features)
"""
import pathlib
import re
import sys

RULES = [
    ("raw-color", re.compile(r"Color\((red|hue|white|\.sRGB|#)|UIColor\(|Color\.(white|red|blue|green|orange|yellow|purple|pink|gray|grey|black|brown|cyan|mint|teal|indigo)\b|(\.foregroundStyle|\.tint)\(\.(white|red|blue|green|orange|yellow|purple|pink|gray|black)\b"),
     "use a Theme.Palette token"),
    ("raw-space", re.compile(r"(\.padding\((\.\w+, )?|spacing: |cornerRadius: |\bwidth: |\bheight: |minHeight: |maxHeight: |lineWidth: )([1-9]\d*(\.\d+)?)\b"),
     "use Theme.Space / Theme.Radius / Theme.Size / Theme.Stroke"),
    ("raw-font", re.compile(r"\.font\(\.system\(size:|Font\.custom|\.custom\(\""), "use a text style or Theme.Typeface"),
    ("raw-motion", re.compile(r"(\.animation\(|withAnimation\()\.(easeIn|easeOut|easeInOut|linear|spring|bouncy|snappy|smooth|interpolatingSpring)"),
     "use Theme.Motion"),
    ("emoji", re.compile(r'"[^"\n]*[\U0001F300-\U0001FAFF☀-➿][^"\n]*"'), "no emoji in product chrome"),
    ("exclamation", re.compile(r'(Text|Label|Button|navigationTitle)\(\s*"[^"\n]*!"'), "no exclamation marks"),
    ("title-case", re.compile(r'(navigationTitle|Button|Label|Text|Eyebrow\(text:)\(?\s*"[A-Z][a-z]+ [A-Z][a-z]+'),
     "sentence case: only the first word is capitalized"),
]

# Identity types are nonisolated: SwiftUI reads ids, hashes and equality off
# the main thread (the lazy stack's async render), and main-actor code inside
# them traps there (build 18's crash under Entry.id). Checked across the app.
# The type's own conformances, not its generic parameters' (a view generic
# over an Identifiable item is no identity type).
IDENTITY = re.compile(r"^\s*(?:(?:private|fileprivate|public|internal)\s+)?(?:struct|enum)\s+\w+(?:<[^>]*>)?[^{<]*\b(Identifiable|Hashable|Equatable)\b")

def lint_identity(path: pathlib.Path):
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if IDENTITY.search(line) and "nonisolated" not in line:
            yield f"{path}:{number}: [isolated-identity] declare identity types nonisolated\n    {line.strip()}"

# SwiftUI runs a transaction closure off the main thread too: one inferred
# @MainActor (written in a view or App body) trapped on every keystroke in
# build 26. A `.transaction {` closure belongs only in a nonisolated type.
TYPE_DECL = re.compile(r"^\s*(?:(?:private|fileprivate|public|internal|nonisolated)\s+)*(?:struct|enum|class|extension)\s")
TRANSACTION = re.compile(r"\.transaction\s*(\{|\()")

def lint_transaction(path: pathlib.Path):
    owner = ""
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if TYPE_DECL.search(line):
            owner = line
        if TRANSACTION.search(line) and not line.lstrip().startswith("//") and "nonisolated" not in owner:
            yield f"{path}:{number}: [isolated-transaction] put transaction closures in a nonisolated type\n    {line.strip()}"

# A name, host, path or id is shown with ExactText (Design/Components.swift):
# no hyphen it doesn't have, and VoiceOver in the user's language (#1180).
# Flags a Text, Button, Label or LabeledContent value whose argument holds one.
# Menu items (`.tag(`) are drawn by the system, so they are left alone.
EXACT_CALL = re.compile(r"(?<![A-Za-z])(Text|Button|Label)\(|LabeledContent\([^)]*value: ")
NAMEISH = re.compile(
    r"model\.name|\.name\b|\bhost\b|\bmachine(\.id)?\b|\bpath\b|\baddress\b|wireName|peerId|filename|lastPathComponent|\.tool\b|\bcircle\b|\bserver\b")

LITERAL = re.compile(r'"[^"\\]*"')

def argument(line: str, start: int) -> str:
    depth, out = 1, []
    for character in line[start:]:
        depth += character == "("
        depth -= character == ")"
        if depth == 0:
            break
        out.append(character)
    return "".join(out)

def lint_exact(path: pathlib.Path):
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if line.lstrip().startswith("//") or ".tag(" in line:
            continue
        for match in EXACT_CALL.finditer(line):
            # Plain literals ("…", systemImage: "…") hold no name; interpolated ones may.
            text = LITERAL.sub('""', argument(line, match.end()))
            if NAMEISH.search(text):
                yield f"{path}:{number}: [exact-text] show a name, host, path or id with ExactText\n    {line.strip()}"
                break

# typesettingLanguage("zxx") stops hyphens but also sets VoiceOver's language
# to "no language": only ExactText, which gives VoiceOver its own, may use it.
ZXX = re.compile(r'identifier: "zxx"')
ZXX_ALLOWED = {"Components.swift"}

def lint_zxx(path: pathlib.Path):
    if path.name in ZXX_ALLOWED:
        return
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if ZXX.search(line):
            yield f"{path}:{number}: [zxx] use ExactText, which keeps VoiceOver's language\n    {line.strip()}"

# A UI test waits through UIWait (RepowireUITests/UIWait.swift), which scales
# each budget for the slower runner and reports a wait that ran long. A raw
# wait passed on a laptop and failed on CI's runner, two to three times slower
# (#1359). A line that means to look without waiting says why: `// unscaled:`.
RAW_WAIT = re.compile(r"(?<![.\w])wait\(for:|XCTWaiter|waitForExistence\(timeout|Date(\.now|\(\))\.addingTimeInterval")

RAW_SLEEP = re.compile(r"Thread\.sleep|(?<![.\w])u?sleep\(")

def lint_waits(path: pathlib.Path):
    if path.name == "UIWait.swift":
        return
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if line.lstrip().startswith("//") or "// unscaled:" in line:
            continue
        if RAW_WAIT.search(line):
            yield f"{path}:{number}: [raw-wait] wait through UIWait, which scales for CI\n    {line.strip()}"
        elif RAW_SLEEP.search(line):
            yield f"{path}:{number}: [raw-sleep] wait for what the sleep stood for (waitToRest, UIWait.until), not a fixed time\n    {line.strip()}"

def lint(path: pathlib.Path):
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if line.lstrip().startswith("//"):
            continue
        for name, pattern, hint in RULES:
            if pattern.search(line):
                yield f"{path}:{number}: [{name}] {hint}\n    {line.strip()}"

def main(argv):
    roots = [pathlib.Path(p) for p in argv] or [pathlib.Path("Repowire/Features")]
    files = sorted(f for root in roots for f in ([root] if root.is_file() else root.rglob("*.swift")))
    findings = [finding for f in files for finding in lint(f)]
    app = sorted(pathlib.Path("Repowire").rglob("*.swift")) if not argv else files
    findings += [finding for f in app for finding in lint_identity(f)]
    findings += [finding for f in app for finding in lint_transaction(f)]
    findings += [finding for f in files for finding in lint_exact(f)]
    findings += [finding for f in app for finding in lint_zxx(f)]
    tests = sorted(pathlib.Path("RepowireUITests").rglob("*.swift")) if not argv else []
    findings += [finding for f in tests for finding in lint_waits(f)]
    print("\n".join(findings) if findings else f"design-lint: {len(files)} files clean")
    return 1 if findings else 0

if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
