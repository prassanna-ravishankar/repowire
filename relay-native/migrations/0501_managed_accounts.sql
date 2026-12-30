-- Login, relay ownership and paid access are independent decisions.
CREATE TABLE managed_accounts (
 github_id TEXT PRIMARY KEY NOT NULL,
 login TEXT NOT NULL,
 role TEXT NOT NULL DEFAULT 'member' CHECK(role IN ('admin','member')),
 tenant TEXT UNIQUE,
 status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','approved','suspended','revoked')),
 monthly_cents INTEGER NOT NULL DEFAULT 0 CHECK(monthly_cents BETWEEN 0 AND 1000000),
 revision INTEGER NOT NULL DEFAULT 0,
 actor TEXT NOT NULL,
 changed_at INTEGER NOT NULL,
 CHECK(status != 'approved' OR tenant IS NOT NULL)
);
CREATE TABLE managed_access_events (
 id INTEGER PRIMARY KEY,
 github_id TEXT NOT NULL,
 actor TEXT NOT NULL,
 action TEXT NOT NULL,
 monthly_cents INTEGER NOT NULL,
 changed_at INTEGER NOT NULL
);
CREATE TRIGGER managed_access_update AFTER UPDATE OF status,tenant,monthly_cents ON managed_accounts
BEGIN
 INSERT INTO managed_access_events(github_id,actor,action,monthly_cents,changed_at)
 VALUES(NEW.github_id,NEW.actor,CASE WHEN OLD.tenant IS NULL AND NEW.tenant IS NOT NULL THEN 'linked' ELSE NEW.status END,NEW.monthly_cents,NEW.changed_at);
END;
CREATE TABLE managed_sessions (
 digest TEXT PRIMARY KEY NOT NULL,
 github_id TEXT NOT NULL REFERENCES managed_accounts(github_id),
 expires INTEGER NOT NULL
);
CREATE INDEX managed_sessions_expiry ON managed_sessions(expires);
CREATE TABLE managed_signins (state TEXT PRIMARY KEY NOT NULL, challenge TEXT NOT NULL, expires INTEGER NOT NULL);
CREATE INDEX managed_signins_expiry ON managed_signins(expires);
-- Promotion requires a fresh sign-in. Demotion cannot leave a privileged session alive.
CREATE TRIGGER managed_role_update AFTER UPDATE OF role ON managed_accounts WHEN OLD.role <> NEW.role
BEGIN
 SELECT RAISE(ABORT,'last admin') WHERE NOT EXISTS(SELECT 1 FROM managed_accounts WHERE role='admin');
 DELETE FROM managed_sessions WHERE github_id=NEW.github_id;
 INSERT INTO managed_access_events(github_id,actor,action,monthly_cents,changed_at)
 VALUES(NEW.github_id,NEW.actor,'role:' || NEW.role,NEW.monthly_cents,NEW.changed_at);
END;
CREATE TRIGGER managed_keep_admin BEFORE DELETE ON managed_accounts WHEN OLD.role='admin'
BEGIN
 SELECT RAISE(ABORT,'demote before deleting');
END;
