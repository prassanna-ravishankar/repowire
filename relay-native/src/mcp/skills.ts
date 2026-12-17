// The relay's skills, served on /mcp through the MCP Skills extension
// (io.modelcontextprotocol/skills, protocol revision 2026-07-28): a client
// that adds this server gets them as <server>:<skill>, with no plugin. They
// are the same for every user, so one catalog serves every request. The
// SKILL.md files sit beside this module and are bundled in as text
// (build-mcp.mjs).
import { type SkillCatalog, SkillsExtension, memorySkillFiles } from "@modelcontextprotocol/server/ext/skills";
import crossAgentPlan from "./skills/cross-agent-plan/SKILL.md";
import crossAgentReview from "./skills/cross-agent-review/SKILL.md";
import delegate from "./skills/delegate/SKILL.md";
import talkToAgents from "./skills/talk-to-agents/SKILL.md";

export const SKILL_FILES: Record<string, string> = {
	"cross-agent-plan/SKILL.md": crossAgentPlan,
	"cross-agent-review/SKILL.md": crossAgentReview,
	"delegate/SKILL.md": delegate,
	"talk-to-agents/SKILL.md": talkToAgents,
};

// The skills change only with a deploy, and they hold nothing per user.
const CACHE = { ttlMs: 300_000, cacheScope: "public" } as const;

let catalog: Promise<SkillCatalog> | undefined;

// skillCatalog is built once per isolate. strict: a skill the extension would
// only warn about fails the build instead (and the tests). A failed build is
// not kept, so the next request tries again.
export function skillCatalog(): Promise<SkillCatalog> {
	catalog ??= SkillsExtension.load(memorySkillFiles(SKILL_FILES), { strict: true, cacheHint: CACHE }).catch((error: unknown) => {
		catalog = undefined;
		throw error;
	});
	return catalog;
}
