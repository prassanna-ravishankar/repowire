// Lane C: OAuth, after the library-or-port decision. /mcp is src/mcp.
import { type Route, notBuilt, route } from "../route";

export const oauthRoutes: Route[] = [
	route("*", "/.well-known/*", notBuilt("C (oauth)")),
	route("*", "/oauth/*", notBuilt("C (oauth)")),
];
