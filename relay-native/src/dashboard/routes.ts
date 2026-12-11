// Lane F: dashboard sign-in and static assets.
import { type Route, notBuilt, route } from "../route";

const dashboard = notBuilt("F (dashboard)");

export const dashboardRoutes: Route[] = [
	route("*", "/auth", dashboard),
	route("*", "/auth/check", dashboard),
	route("*", "/dashboard", dashboard),
	route("*", "/_next/*", dashboard),
	route("*", "/brand/*", dashboard),
	route("*", "/favicon.ico", dashboard),
];
