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
}

export interface RunResult {
	status: "done" | "unanswered";
	reason: string | null; // why unanswered
	text: string | null;
	usage: Usage;
}

export interface Runtime {
	run(input: RunInput): Promise<RunResult>;
}

const NO_USAGE: Usage = { tokensIn: 0, tokensOut: 0, costUsd: 0 };

// echoRuntime answers with the text it was given, as the daemon's hooks
// would see it, and costs nothing.
export const echoRuntime: Runtime = {
	async run(input) {
		return { status: "done", reason: null, text: `echo from ${input.agent}: ${input.text}`, usage: NO_USAGE };
	},
};
