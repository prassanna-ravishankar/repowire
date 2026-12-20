// What runs a managed agent's turn. The Managed object owns identity,
// records and spend; a runtime only answers text with text and says what it
// cost. The local runtime answers deterministically and spends nothing, so
// the whole protocol is tested with no model provider; a hosted runtime
// (pi-durable, a model gateway) is a later implementation of the same
// interface, loaded lazily so the Worker's startup never pays for it.

export interface RunInput {
	agent: string;
	op: string;
	text: string; // the framed peer-message
	maxSteps: number;
	signal: AbortSignal;
}

export interface Usage {
	tokensIn: number;
	tokensOut: number;
	costUsd: number;
	// reported: the provider said so. estimated: the runtime's figure, for
	// an outcome the provider did not confirm (timeout, error, no usage in
	// the answer, interruption). Both count against the budgets; the ledger
	// keeps them apart.
	basis: "reported" | "estimated";
}

// Bound is a runtime's answer before a run is admitted: the most the run can
// cost, held against the budgets until it settles, or why it may not run.
export type Bound = { holdUsd: number } | { refusal: string };

export interface RunResult {
	status: "done" | "unanswered";
	reason: string | null; // why unanswered
	text: string | null;
	usage: Usage;
}

export interface Runtime {
	// bound is checked before admission, synchronously; a runtime without
	// one holds nothing (it spends nothing).
	bound?(input: { agent: string; text: string }): Bound;
	run(input: RunInput): Promise<RunResult>;
}

export const NO_USAGE: Usage = { tokensIn: 0, tokensOut: 0, costUsd: 0, basis: "reported" };

// noProviderRuntime is what a tenant runs on until an inference provider
// is configured (src/managed/README.md): every run ends unanswered, loudly,
// and nothing is charged.
export const noProviderRuntime: Runtime = {
	async run() {
		return { status: "unanswered", reason: "no_provider: managed has no inference provider configured", text: null, usage: NO_USAGE };
	},
};

// echoRuntime answers with the text it was given, as the daemon's hooks
// would see it, and costs nothing. Test-only: tests install it.
export const echoRuntime: Runtime = {
	async run(input) {
		return { status: "done", reason: null, text: `echo from ${input.agent}: ${input.text}`, usage: NO_USAGE };
	},
};
