// Assemble either static export. No relay bindings, Worker code or DNS changes.
import { readFileSync, writeFileSync, existsSync } from 'node:fs';
import { join } from 'node:path';

const [site, dir] = process.argv.slice(2);
if (!['web', 'docs'].includes(site) || !dir) throw Error('Expected web|docs and export directory');
for (const file of ['index.html', '404.html', site === 'docs' ? 'search.json' : '_next/static']) {
  if (!existsSync(join(dir, file))) throw Error('Missing ' + file);
}
for (const file of ['_redirects', '_worker.js', 'wrangler.json', 'wrangler.toml']) {
  if (existsSync(join(dir, file))) throw Error('Unexpected ' + file);
}
const headers = readFileSync(new URL('./headers', import.meta.url), 'utf8');
const cache = site === 'docs'
  ? '/assets/*\n  Cache-Control: public, max-age=86400'
  : '/_next/static/*\n  Cache-Control: public, max-age=31536000, immutable';
writeFileSync(join(dir, '_headers'), headers + cache + '\n');
writeFileSync(join(dir, 'health'), 'ok\n');
