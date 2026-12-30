// repowire-relay-d-retired: the retired /d/{key}/... path. Old clients put
// the relay key in the URL, and anything that sees a URL can record it. So
// /d/ is routed to this Worker, never to a relay (a zone route on
// relay.repowire.io/d/*, applied with the native relay switch), and this
// Worker keeps nothing: every logging and observability option is off in
// d-retired.wrangler.jsonc, and it reads neither the URL nor the request. It
// answers every request alike, so nothing about the path can vary the answer.
const BODY = "410 Gone: /d/ links are retired, because they carried your relay key in the URL.\nSign in at https://relay.repowire.io/dashboard instead, and update Repowire if an old version gave you this link.\nIf you shared that link, rotate the key: repowire advanced relay rotate-key\n";

export default {
	async fetch(): Promise<Response> {
		return new Response(BODY, {
			status: 410,
			headers: {
				"Content-Type": "text/plain; charset=utf-8",
				"Cache-Control": "no-store",
				"X-Content-Type-Options": "nosniff",
				// The page is reached by a URL holding a key: never send it on.
				"Referrer-Policy": "no-referrer",
				// Which Worker answered: the T0 smoke check reads it.
				"X-Repowire-Relay": "d-retired",
			},
		});
	},
} satisfies ExportedHandler;
