// Lane C: OAuth and MCP, after the library-or-port decision.
import { type Route, notBuilt, route } from "../route";

export const oauthRoutes: Route[] = [
	route("*", "/.well-known/*", notBuilt("C (oauth)")),
	route("*", "/oauth/*", notBuilt("C (oauth)")),
	route("*", "/mcp", notBuilt("C (mcp)")),
];
