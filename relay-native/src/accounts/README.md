# GitHub sign-in for Managed

The portal requires an exact match for `MANAGED_ORIGIN`. It opens in accounts mode or during explicit public enrollment. The administrative role and access to compute are separate.

## Provisioning

1. Register a dedicated GitHub OAuth App with homepage `https://relay.repowire.io/managed` and callback `https://relay.repowire.io/managed/github/callback`. Use a separate app and HTTPS origin for staging. Leave device flow off. No repository or email scope is needed. The OAuth credentials for remote MCP are unrelated.
2. Store the dedicated client ID and secret in the operator vault. Bind `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` on the relay only. Never put the secret into web build variables, arguments or output. Set `MANAGED_ORIGIN` to the canonical origin without a trailing slash. Ensure URL logging is off for callback paths including downstream proxies.
3. Apply the reviewed D1 migration `0501_managed_accounts.sql` once. The relay reads current grants before each operation and passes the monthly ceiling to the private service. Only the relay should have a binding to the Managed namespace. The service must stay private. Rehearse on isolated infrastructure first.
4. Deploy the updated private service in owner mode first. Rebuild the web assets and deploy the updated relay in owner mode with `MANAGED_ENROLLMENT=public`. Anyone can sign in with GitHub. Members can link their own relay and queue a pending request. Only the verified admin can claim the existing pilot relay, and that admin cannot link a different relay during enrollment. Existing pilot budgets continue to apply. No other tenant can receive access during enrollment.
5. Sign into the dashboard with the pilot owner key, then use GitHub at `/managed` in the same browser. Independently verify the numeric GitHub ID. Run the operator-only `bootstrap.sql` once with that ID bound as text. Require one returned row. Sign in again because the role change invalidates sessions. Only the verified admin can now link the pilot and approve its own monthly ceiling.
6. Verify the only approved row belongs to the pilot, the ceiling is correct and Scout is available. Switch the relay to `MANAGED_ENABLED=accounts` first and remove `MANAGED_ENROLLMENT`. The updated owner service accepts the relay's ceiling for the pilot. Verify it via the dashboard, then switch the private service to accounts and verify again. Defer other approvals until both services are in accounts mode. Switching the service first would deny the pilot's requests without a grant. If recovery is needed, disable Managed while fixing the issue. Returning to owner mode would bypass suspensions and account ceilings.

## Operation

Sign-in uses GitHub's authorization code flow with S256 PKCE. The browser holds a short-lived HttpOnly verifier. State is single-use, with a ten-minute expiry. The server reads the GitHub identity once and discards the access token. The app session expires in eight hours. Only a digest of its cookie is retained. Signing out of Managed ends that session separately from the relay dashboard.

The first visitor gets no privileges. Roles live in D1. Changes require an active admin, a matching account revision, a same-origin JSON POST, and a different target for role edits. Changing a role ends that user's sessions. To replace the initial admin, promote another verified account, have them sign in again, then have them demote the old one.

A linked relay is unique and cannot be reassigned from the panel. Approved membership is independent of admin rights. Removing compute does not demote an administrator. To remove both privileges, demote first and revoke compute separately. Inspect the latest 50 changes from Activity log. The audit table retains older changes. No Stripe charge, credit purchase or recurring billing is implemented.
