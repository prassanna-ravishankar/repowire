# Deployment

## Local deployment

Most users run only the local daemon installed by `repowire setup`. The dashboard is served from the daemon at `localhost:8377/dashboard`.

## Hosted surfaces

Repowire also ships hosted surfaces:

- [Documentation](https://docs.repowire.io) is a Zensical export published on release tags to the `repowire-docs` Cloudflare Worker. It tracks the [released binary](../contributing/versioning.md#releasing).
- [Website](https://repowire.io) is a Next.js export from main served by the `repowire-web` Cloudflare Worker.
- The [hosted relay](relay.md#deploying-the-hosted-relay) serves its own dashboard assets. Website and documentation deployments leave the relay unchanged.

## Contributor notes

Run docs builds before touching public docs:

```bash
uvx --from zensical==0.0.43 zensical build --strict
```

Use the pre-PR hygiene check before opening a PR:

```bash
scripts/pre-pr-hygiene.sh
```

## Related

- [Contributing](../contributing/index.md)
- [Pre-PR hygiene](../contributing/pre-pr-hygiene.md)
- [Operate: relay](relay.md)
