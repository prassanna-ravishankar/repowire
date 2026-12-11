// Lane C: OAuth, after the library-or-port decision. /mcp is src/mcp.
// Built ahead of the decision: the consent page (consent.ts) and the front
// of its POST. The consent GET needs the client store, so it waits.
import { type Route, notBuilt, route } from "../route";
import { consentPost } from "./consent";

export const oauthRoutes: Route[] = [
	route("POST", "/oauth/authorize", consentPost),
	route("*", "/.well-known/*", notBuilt("C (oauth)")),
	route("*", "/oauth/*", notBuilt("C (oauth)")),
];
