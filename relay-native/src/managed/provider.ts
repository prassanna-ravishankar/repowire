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
	// The visible answer, or null when the provider sent none (a thinking
	// model that spent its whole output on reasoning sends none).
	text: string | null;
	// What the provider reported, or null when it reported nothing usable.
	usage: Usage | null;
	// Why the text ended: the model stopped, the output cap cut it, or
	// something else the provider named.
	finish: "stop" | "length" | "other";
	// The answer's shape, for the log: field names and types, counts and
	// the finish reason, never content.
	shape: string;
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

// MalformedResponse is a provider answer the adapter could not read: no
// text and no usage. The request did happen, so the caller charges the
// hold. `shape` describes the answer without its content, for the log.
export class MalformedResponse extends Error {
	constructor(detail: string, readonly shape: string) {
		super(`malformed_response: ${detail}`);
	}
}

// Workers AI models: prices read from developers.cloudflare.com by the
// orchestrator on 2026-12-20 (glm-4.7-flash: 131072 context), and the
// request fields the model needs. GLM 4.7 reasons by default; the first
// smoke (2026-12-20) came back with usage and no text, which a reasoning
// pass that spent the whole output cap would explain (the answer's shape was
// not kept, so this is the likely cause, not a confirmed one). Thinking is
// off for this single-turn use through chat_template_kwargs.enable_thinking,
// which the binding's type for the model documents; the smoke passed with
// it. A price change is a new entry, not an edit.
export interface ModelEntry extends Price {
	context: number;
	request: Record<string, unknown>;
}
export const WORKERS_AI_MODELS: Record<string, ModelEntry> = {
	"@cf/zai-org/glm-4.7-flash": {
		inputPerM: 0.0605,
		outputPerM: 0.4,
		context: 131072,
		source: "developers.cloudflare.com/workers-ai/models/glm-4.7-flash, 2026-12-20",
		request: { chat_template_kwargs: { enable_thinking: false } },
	},
};
export const DEFAULT_WORKERS_AI_MODEL = "@cf/zai-org/glm-4.7-flash";

// The binding's one method as this module uses it. The generated Ai type keys
// its inputs and outputs by model id; the model here is configuration, so
// the call is typed by shape and its answer read by field.
export interface AiBinding {
	run(model: string, inputs: Record<string, unknown>): Promise<unknown>;
}

// workersAI completes through the account's AI binding: a chat completion
// with a system and a user message, bounded by max_completion_tokens, plus
// the model's own request fields. The answer is read by field, in either
// shape Workers AI uses (OpenAI-style choices, or the older {response}).
export function workersAI(ai: AiBinding, model: string = DEFAULT_WORKERS_AI_MODEL): Provider {
	const entry = WORKERS_AI_MODELS[model];
	if (!entry) throw new Error(`no price for Workers AI model ${model}; add it to WORKERS_AI_MODELS`);
	return {
		name: "workers-ai",
		model,
		price: entry,
		context: entry.context,
		async complete(request) {
			const raw = await ai.run(model, {
				...entry.request,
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

// readCompletion reads a Workers AI text-generation answer by field. An
// answer with usage but no text is a completion without text (the caller
// charges the usage); one with neither is malformed.
export function readCompletion(raw: unknown): Completion {
	const shape = shapeOf(raw);
	if (!raw || typeof raw !== "object") throw new MalformedResponse("answer is not an object", shape);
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
	const usage = r.usage as Record<string, unknown> | undefined;
	const n = (v: unknown) => (typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : null);
	const input = n(usage?.prompt_tokens);
	const output = n(usage?.completion_tokens);
	const counted = input !== null && output !== null ? { input, output } : null;
	if (typeof text !== "string" && !counted) throw new MalformedResponse("answer has no text", shape);
	return {
		text: typeof text === "string" ? text : null,
		usage: counted,
		finish: finish === "stop" ? "stop" : finish === "length" ? "length" : "other",
		shape,
	};
}

// shapeOf describes a provider answer without its content: top-level field
// names, the first choice's field names and the types of its message's
// fields, the finish reason and the token counts. Safe for a log.
export function shapeOf(raw: unknown): string {
	if (!raw || typeof raw !== "object") return `type=${raw === null ? "null" : typeof raw}`;
	const r = raw as Record<string, unknown>;
	const parts = [`fields=${Object.keys(r).sort().join(",")}`];
	if (Array.isArray(r.choices)) {
		parts.push(`choices=${r.choices.length}`);
		const first = r.choices[0] as Record<string, unknown> | undefined;
		if (first && typeof first === "object") {
			parts.push(`choice0=${Object.keys(first).sort().join(",")}`);
			const message = first.message as Record<string, unknown> | undefined;
			if (message && typeof message === "object") {
				parts.push(`message=${Object.keys(message).sort().map((k) => `${k}:${message[k] === null ? "null" : typeof message[k]}${typeof message[k] === "string" ? `(${(message[k] as string).length})` : ""}`).join(",")}`);
			}
			if (typeof first.finish_reason === "string") parts.push(`finish=${first.finish_reason}`);
		}
	} else if ("response" in r) {
		parts.push(`response:${r.response === null ? "null" : typeof r.response}${typeof r.response === "string" ? `(${r.response.length})` : ""}`);
	}
	const usage = r.usage as Record<string, unknown> | undefined;
	if (usage && typeof usage === "object") {
		parts.push(`usage=${["prompt_tokens", "completion_tokens", "total_tokens"].filter((k) => k in usage).map((k) => `${k}:${typeof usage[k] === "number" ? usage[k] : typeof usage[k]}`).join(",")}`);
	}
	return parts.join(" ");
}
