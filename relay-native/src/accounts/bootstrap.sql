-- Operator only. Bind ?1 to the independently verified numeric GitHub ID as text.
-- This is intentionally outside migrations. Never give the first visitor admin rights.
UPDATE managed_accounts
SET role = 'admin', actor = 'bootstrap', changed_at = unixepoch() * 1000, revision = revision + 1
WHERE github_id = ?1 AND role = 'member'
AND NOT EXISTS (SELECT 1 FROM managed_accounts WHERE role = 'admin')
AND NOT EXISTS (SELECT 1 FROM managed_access_events WHERE action = 'role:admin')
RETURNING github_id, role;
