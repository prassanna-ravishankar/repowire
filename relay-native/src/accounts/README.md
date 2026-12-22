# GitHub sign-in for Managed

This code is dormant unless the relay uses `MANAGED_ENABLED=accounts` and the request matches `MANAGED_ORIGIN` exactly. The owner-only deployment remains independent. The administrative role and access to compute are separate.

## Provisioning

1. Register a dedicated GitHub OAuth App with homepage `https://relay.repowire.io/managed` and callback `https://relay.repowire.io/managed/github/callback`. Use a separate app and HTTPS origin for staging. Leave device flow off. No repository or email scope is needed. The OAuth credentials for remote MCP are unrelated.
2. Store the dedicated client ID and secret in the operator vault. Bind `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` on the relay only. Never put the secret into web build variables, arguments or output. Set `MANAGED_ORIGIN` to the canonical origin without a trailing slash. Ensure URL logging is off for callback paths including downstream proxies.
3. Apply the reviewed D1 migration `0501_managed_accounts.sql` once. The relay reads current grants before each operation and passes the monthly ceiling to the private service. Only the relay should have a binding to the Managed namespace. The service must stay private. Rehearse on isolated infrastructure first. Do not mix the pilot and accounts modes across services during a live switch.
4. Sign in through GitHub. Verify the numeric GitHub ID with the operator independently. Run the operator-only `bootstrap.sql` once on the target database, binding the verified ID as text. Require one returned row. It cannot grant a second initial admin. A new login is required after role changes.
5. For compute, open the relay dashboard with an owner key. Return to Managed and explicitly link it. Verify the intended owner and existing pilot budgets before approving a monthly ceiling. Never enable the accounts mode as a blind replacement for the existing pilot. Keep the existing machine home configuration and plan a fail-closed rollback.

## Operation

Sign-in uses GitHub's authorization code flow with S256 PKCE. The browser holds a short-lived HttpOnly verifier. State is single-use, with a ten-minute expiry. The server reads the GitHub identity once and discards the access token. The app session expires in eight hours. Only a digest of its cookie is retained. Signing out of Managed ends that session separately from the relay dashboard.

The first visitor gets no privileges. Roles live in D1. Changes require an active admin, a matching account revision, a same-origin JSON POST, and a different target for role edits. Changing a role ends that user's sessions. To replace the initial admin, promote another verified account, have them sign in again, then have them demote the old one.

A linked relay is unique and cannot be reassigned from the panel. Approved membership is independent of admin rights. Removing compute does not demote an administrator. To remove both privileges, demote first and revoke compute separately. Inspect the latest 50 changes from Activity log. The audit table retains older changes. No Stripe charge, credit purchase or recurring billing is implemented.
