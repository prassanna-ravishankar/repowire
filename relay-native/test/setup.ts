// Applies every D1 migration before each test file (see vitest.config.mts).
// Owned by the integrator; a lane's test needs no migration setup of its own.
import { type D1Migration, applyD1Migrations } from "cloudflare:test";
import { env } from "cloudflare:workers";

const testEnv = env as unknown as { RELAY_DB: D1Database; TEST_MIGRATIONS: D1Migration[] };
await applyD1Migrations(testEnv.RELAY_DB, testEnv.TEST_MIGRATIONS);
