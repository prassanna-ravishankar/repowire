# Deployment

## Local deployment

Most users run only the local daemon installed by `repowire setup`. The dashboard is served from the daemon at `localhost:8377/dashboard`.

## Hosted surfaces

Repowire also ships hosted surfaces:

- Docs site: Zensical static site built by `.github/workflows/docs.yml` and deployed on each release tag, so it matches the released binary (see [versioning](../contributing/versioning.md#releasing)).
- Dashboard web bundle: built separately for the daemon and hosted web deployment.
- Relay: the Go relay in a Cloudflare Container behind a Worker (`deploy/cloudflare/`), since 2026-12-17. The GKE relay deployment's workflow and Helm chart were removed from the repository on 2026-12-17 (git history keeps them). See [relay](relay.md#deploying-the-hosted-relay).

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
