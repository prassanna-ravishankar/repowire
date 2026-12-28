"""Stage policy pages in a separate preview checkout. Never edit the live website."""
import json
from pathlib import Path
import shutil
import tempfile

here = Path(__file__).resolve().parent
web = here.parents[1] / 'web'
target = Path(tempfile.mkdtemp(prefix="repowire-policy-")) / "web"
shutil.copytree(web, target, ignore=shutil.ignore_patterns(
    "node_modules", ".next", "out", ".env*", "*.tsbuildinfo", ".wrangler"))
pages = ("privacy", "terms", "support")
for page in pages:
    body = (here / "policies" / (page + ".md")).read_text()
    for other in pages:
        body = body.replace(f"]({other}.md)", f"](/{other})")
    folder = target / "app" / page
    folder.mkdir()
    (folder / "page.tsx").write_text(
        'import Policy from "../ui/Policy";\n\n'
        'export const metadata = { title: ' + json.dumps(body.splitlines()[0][2:]) + ' };\n'
        'export default function Page() {\n'
        '  return <Policy body={' + json.dumps(body, ensure_ascii=False) + '} />;\n}\n')
shutil.copyfile(here / "Policy.tsx", target / "app/ui/Policy.tsx")
print(target)
