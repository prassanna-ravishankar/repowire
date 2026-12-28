# Repowire remote MCP directory draft

Run from the root of a full checkout with Python 3.10 or later.

```sh
python3 -B plugins/openai/reviewer/check.py
python3 plugins/openai/build.py
unzip -t plugins/openai/dist/*.zip
```

The workflow checks pull requests. A manual run also stores a draft artifact for seven days. Extract the GitHub artifact wrapper first. The inner ZIP must have plugin.json and mcp.json at its root. The workflow never contacts the submission portal.

## Package sources

Edit the two manifests here. The builder reads the four skills and tool declarations from relay-native/src/mcp. The logo is a square PNG exported from web/public/brand/logo-mark.svg. The ZIP file list deliberately excludes tests, evidence, credentials, policy drafts and reviewer data. Use the OpenAI portal to validate the documented OAuth extension. A generic MCP schema alone does not support that extension.

## Launch settings

Prassanna Ravishankar operates Repowire Remote from the UK. The plugin is free at launch. The manifest explicitly sets `publication.countries` to an empty array for all countries available in the directory. Confirm the selected verified identity and the imported country setting in the portal. A connected agent may have its own provider charges.

## Website preview

Run `python3 plugins/openai/preview.py`. In the temporary directory it prints, run `npm ci && npm run build` and inspect the three exported pages in out/. The ordinary site build does not include them. Resolve every bracketed instruction, confirm support and retention details, approve the final wording and then move the reviewed Policy component and generated routes into web/app. Verify all three public links while signed out before using the package.

## Relay and reviewer checks

1. Confirm the deployed revision at /health. Apply only the reviewed relay changes to that revision. Preserve any production-only functionality and bindings. Test with `npm test -- test/openai test/mcp test/oauth` in relay-native. After approval, verify authenticated tools/list on the separate demo connection.
2. When the portal issues its public proof, configure OPENAI_APPS_CHALLENGE on the specified relay host. Verify an anonymous HTTPS GET of /.well-known/openai-apps-challenge returns that exact value with no newline. An unset binding returns 404. Never use a relay key as a challenge.
3. Follow [the recording script](reviewer/README.md) with an isolated demo tenant. Confirm both read and write consent. Store reviewer credentials privately and supply them only in the portal's private fields. Add the accessible walkthrough URL as extensions.com.openai.review.demo_recording_url in plugin.json. Rebuild and recheck the package.
4. Verify the publisher name, permissions, availability, pricing, support links, review cases and release notes. Resolve scan findings. The owner makes attestations and submits.

[Submission guide](https://developers.openai.com/plugins/deploy/submission) · [Guidelines](https://developers.openai.com/plugins/plugin-guidelines)

## Verify before handoff

Run `python3 plugins/openai/preflight.py` for an anonymous, read-only check of the public relay, its OAuth endpoints, policy URLs and demo URL configuration. It exits nonzero while any checked item is open. It cannot verify organization identity, credentials or automated portal scans. The [local rehearsal](reviewer/README.md#local-end-to-end-rehearsal) exercises OAuth and all six tools using an isolated daemon without external accounts.
