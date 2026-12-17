// A .md import is the file's text: build-mcp.mjs bundles it with esbuild's
// text loader (the skills, src/mcp/skills.ts).
declare module "*.md" {
	const text: string;
	export default text;
}
