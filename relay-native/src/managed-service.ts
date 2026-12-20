// Private service. No route, preview or public provisioner.
// Only the relay's cross-script Durable Object binding invokes Managed.
export { Managed } from "./managed/object";

export default {
	fetch() {
		return new Response(null, { status: 404 });
	},
};
