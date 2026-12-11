// Lane B: keys, pairing, devices, shares, and the machines' REST views.
import { type Route, notBuilt, route } from "../route";

export const apiRoutes: Route[] = [
	route("*", "/api/v1/*", notBuilt("B (keys, pairing, shares)")),
	route("*", "/s/*", notBuilt("B (shares)")),
	route("*", "/d/*", notBuilt("B (legacy token tunnel)")),
];
