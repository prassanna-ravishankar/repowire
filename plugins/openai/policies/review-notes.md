# Policy draft review notes

Operator review only. Not one of the three pages: `preview.py` stages only privacy, terms and support, and `build.py` packages an explicit file list.

## Confirmed by the operator

- Operator: Prassanna Ravishankar, operating from the United Kingdom.
- Support alias: support@repowire.io, forwarded by Cloudflare Email Routing to Google mail.
- Free at launch, offered in every country where the directory makes the plugin available.

## Verified from source and public records

- Relay behavior and retention: production relay commit `05f0c764` (`relay-native/src/oauth/*`, `reqlog.ts`, `limiter.ts`, `keys.ts`, `api/pairing.ts`, `tunnel/machines.ts`, `migrations/*`, `wrangler.jsonc`). Daemon behavior: `v0.25.0` (`daemon-go/config/config.go`, `service/delivery.go`, `state/queued_deliveries.go`).
- OAuth library `@cloudflare/workers-oauth-provider` 1.4.2: grant expiry fixed at consent plus 30 days (no idle TTL configured), client registration default 90 days with renewal.
- repowire.io MX records point to `route{1,2,3}.mx.cloudflare.net` (Email Routing). The Google destination is from the operator, not DNS.
- Cloudflare docs: Workers Logs maximum retention 7 days, head sampling defaults to 100% ([Workers Logs](https://developers.cloudflare.com/workers/observability/logs/workers-logs/)); D1 Time Travel always on, 7 days on Free and 30 days on Paid ([Time Travel](https://developers.cloudflare.com/d1/reference/time-travel/)); SQLite Durable Objects restorable for 30 days ([SQLite storage API](https://developers.cloudflare.com/durable-objects/api/sqlite-storage-api/)); KV changes can take 60 seconds or more to propagate ([How KV works](https://developers.cloudflare.com/kv/concepts/how-kv-works/)); Email Routing forwards in real time without queuing ([Postmaster](https://developers.cloudflare.com/email-routing/postmaster/)).
- UK law on legislation.gov.uk: UK GDPR [Article 12](https://www.legislation.gov.uk/eur/2016/679/article/12) (free of charge unless manifestly unfounded or excessive; identity checks may delay a request; time limits now in Article 12A). Data Protection Act 2018 [section 164A](https://www.legislation.gov.uk/ukpga/2018/12/section/164A) (complaints to the controller, acknowledged within 30 days; in force 19 June 2026). [Article 77](https://www.legislation.gov.uk/eur/2016/679/article/77) was omitted on 19 June 2026, and the regulator is referred to as "the Commission" after the Data (Use and Access) Act 2025.
- ico.org.uk refuses automated readers, so no ICO guidance page was read. Check the regulator's name, complaint page and the Article 12A response period by hand.

## Proposed terms (operator and counsel to accept or change)

- Lawful bases: contract for connecting, discovery and delivery; legitimate interests for security, abuse prevention and support.
- Governing law: England and Wales. Confirm against where the operator is based in the UK.
- Content permissions for routing and storage, and the notice to give before any charges.
- Suspension, changes, service limitations, liability, consumer rights and disputes.
- Wording that support has no promised response time.

## Unknown operating practices (operator to supply)

- Postal address and effective date. Eligibility, such as a minimum age.
- Cloudflare plan: decides whether D1 restore history is 7 or 30 days. The notice says "up to 30 days".
- Workers Logs details attached to console lines in production, and any Logpush or other log export.
- Support mailbox retention, who can read it, and whether Google mail settings keep deleted mail.
- How account records with no automatic expiry (relay key records, account revocation time, home machine record) are deleted on request, and how a requester proves control of a relay key.
- International transfer safeguards for Cloudflare and Google.
- Whether a data protection fee registration is needed.
- Regulator's current name and complaint page.
