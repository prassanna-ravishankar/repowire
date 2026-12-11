-- Lane B: the lookups the Go relay answered from memory, as indexes. The
-- tables keep 0001's shape (a Go snapshot migrates row for row); only these
-- are added.

-- A tenant's keys: its devices, and the rotated keys revoke-previous ends.
CREATE INDEX relay_keys_tenant ON relay_keys(tenant_id);
-- A pairing by its claim secret (collect), and a tenant's live pairings.
CREATE INDEX relay_pairings_claim ON relay_pairings(claim_hash);
CREATE INDEX relay_pairings_tenant ON relay_pairings(tenant_id);
