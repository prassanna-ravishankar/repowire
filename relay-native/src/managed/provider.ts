// An inference provider: one completion for one turn. The Managed object
// owns identity, records and spend, and provider_runtime.ts owns the bounds;
// a provider only turns text into text and says what it used. Two
// implementations: Workers AI (the account's binding, no credential) and the
// test fake in test/managed-provider.test.ts.

export interface Price {
	// Dollars per million tokens, and where the figure came from.
	inputPerM: number;
	outputPerM: number;
	source: string;
}

export interface Usage {
	input: number;
	output: number;
}

export interface CompletionRequest {
	system: string;
	user: string;
	maxOutputTokens: number;
	signal: AbortSignal;
}

export interface Completion {
	text: string;
	// What the provider reported, or null when it reported nothing usable.
	usage: Usage | null;
	// Why the text ended: the model stopped, the output cap cut it, or
	// something else the provider named.
	finish: "stop" | "length" | "other";
}

export interface Provider {
	readonly name: string;
	readonly model: string;
	readonly price: Price;
	// The model's context window in tokens: the most input one call can
	// carry, and so the input side of a run's hold.
	readonly context: number;
	// Exactly one request to the provider. It may throw; a throw after the
	// request left is an unknown outcome, and the caller charges for it.
	complete(request: CompletionRequest): Promise<Completion>;
}

// MalformedResponse is a provider answer the adapter could not read. The
// request did happen, so the caller charges its estimate.
export class MalformedResponse extends Error {
	constructor(detail: string) {
		super(`malformed_response: ${detail}`);
	}
}

// Workers AI models and prices, read from developers.cloudflare.com by the
// orchestrator on 2026-12-20 (glm-4.7-flash: 131072 context). Estimates are
// frozen when a run is recorded; a price change is a new entry, not an edit.
export const WORKERS_AI_MODELS: Record<string, Price & { context: number }> = {
	"@cf/zai-org/glm-4.7-flash": { inputPerM: 0.0605, outputPerM: 0.4, context: 131072, source: "developers.cloudflare.com/workers-ai/models/glm-4.7-flash, 2026-12-20" },
};
export const DEFAULT_WORKERS_AI_MODEL = "@cf/zai-org/glm-4.7-flash";

// The binding's one method as this module uses it. The generated Ai type keys
// its inputs and outputs by model id; the model here is configuration, so
// the call is typed by shape and its answer read by field.
export interface AiBinding {
	run(model: string, inputs: Record<string, unknown>): Promise<unknown>;
}

// workersAI completes through the account's AI binding: a chat completion
// with a system and a user message, bounded by max_completion_tokens. The
// answer is read by field, in either shape Workers AI uses (OpenAI-style
// choices, or the older {response}); anything else is malformed.
export function workersAI(ai: AiBinding, model: string = DEFAULT_WORKERS_AI_MODEL): Provider {
	const price = WORKERS_AI_MODELS[model];
	if (!price) throw new Error(`no price for Workers AI model ${model}; add it to WORKERS_AI_MODELS`);
	return {
		name: "workers-ai",
		model,
		price,
		context: price.context,
		async complete(request) {
			const raw = await ai.run(model, {
				messages: [
					{ role: "system", content: request.system },
					{ role: "user", content: request.user },
				],
				max_completion_tokens: request.maxOutputTokens,
			});
			return readCompletion(raw);
		},
	};
}

// readCompletion reads a Workers AI text-generation answer by field.
export function readCompletion(raw: unknown): Completion {
	if (!raw || typeof raw !== "object") throw new MalformedResponse("answer is not an object");
	const r = raw as Record<string, unknown>;
	let text: unknown;
	let finish: unknown;
	if (Array.isArray(r.choices)) {
		const first = r.choices[0] as Record<string, unknown> | undefined;
		const message = first?.message as Record<string, unknown> | undefined;
		text = message?.content;
		finish = first?.finish_reason;
	} else {
		text = r.response;
	}
	if (typeof text !== "string") throw new MalformedResponse("answer has no text");
	const usage = r.usage as Record<string, unknown> | undefined;
	const n = (v: unknown) => (typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : null);
	const input = n(usage?.prompt_tokens);
	const output = n(usage?.completion_tokens);
	return {
		text,
		usage: input !== null && output !== null ? { input, output } : null,
		finish: finish === "stop" ? "stop" : finish === "length" ? "length" : "other",
	};
}
