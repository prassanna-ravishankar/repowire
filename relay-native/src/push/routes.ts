// Lane D: push devices and APNs.
import { type Route, notBuilt, route } from "../route";

export const pushRoutes: Route[] = [route("*", "/push/*", notBuilt("D (push)"))];
