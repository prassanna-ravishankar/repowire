# Public static sites

Clusterkit owns DNS and the two exact host routes. These Workers serve only static exports. The relay has its own dashboard build and deploy process.

Web builds main after web changes. Docs builds release tags. Pull requests only build. Automatic deploys require repository variable `SITES_DEPLOY_ENABLED=true` and the `static-sites` GitHub environment restricted to main and release tags, with `CLOUDFLARE_ACCOUNT_ID` and secret `CLOUDFLARE_API_TOKEN` (Workers Scripts Write). Keep credentials out of build steps.

For a manual deployment use a clean checkout of the reviewed tooling, Node 22 and the matching build output. To publish older docs, build the release tag in a separate clean checkout and copy its site directory into the tooling checkout. Run only the commands for the desired site.

```bash
npm ci --ignore-scripts --prefix relay-native

# Website
(cd web && npm ci && npm test -- --run && npm run build)
node deploy/sites/prepare.mjs web web/out
relay-native/node_modules/.bin/wrangler deploy --config deploy/sites/web.jsonc

# Documentation, from a release with this tooling
uvx --from zensical==0.0.43 zensical build --strict
node deploy/sites/prepare.mjs docs site
relay-native/node_modules/.bin/wrangler deploy --config deploy/sites/docs.jsonc
```

Supply Cloudflare credentials only to Wrangler. Use `--dry-run` to validate before publishing. Verify the home page, static assets, search, a missing path (404), and `/health` on the changed host. Expect `X-Repowire-Served-By: static-assets`. To roll back, restore the previous version of that Worker in Cloudflare. Keep DNS and the relay unchanged.
