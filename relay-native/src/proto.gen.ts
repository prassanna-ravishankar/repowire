// Code generated from daemon-go/proto/relay.go by TestRelayTSMatchesProto. DO NOT EDIT.
// Regenerate: cd daemon-go && UPDATE_RELAY_TS=1 go test ./proto -run TestRelayTS

// Relay -> daemon: a tunnelled HTTP request and its daemon -> relay answer.
export const RelayHTTPRequest = "http_request";
export const RelayHTTPResponse = "http_response";
// Relay -> daemon: open or cancel a streamed request (an event stream).
export const RelayStreamRequest = "http_stream_request";
export const RelayStreamCancel = "http_stream_cancel";
// Daemon -> relay: a stream's head, body chunks and end.
export const RelayStreamStart = "http_stream_start";
export const RelayStreamChunk = "http_stream_chunk";
export const RelayStreamEnd = "http_stream_end";
// Cross-machine: a daemon announces itself, lists its tenant's machines,
// and asks another machine (re-issued by the relay under its own id).
export const RelayMachineHello = "machine_hello";
export const RelayMachineHelloAck = "machine_hello_ack";
export const RelayMachineList = "machine_list";
export const RelayMachineRequest = "machine_request";
export const RelayMachineResponse = "machine_response";
// Relay -> daemon: another machine's machine_request, re-issued under a
// relay-minted request_id with from_machine set; answered by http_response.
export const RelayRemoteRequest = "remote_request";
// Daemon -> relay: a push notification to send; relay -> daemon: its result.
export const RelayPush = "push";
export const RelayPushResult = "push_result";
// Relay -> daemon keepalive and its answer.
export const RelayPing = "ping";
export const RelayPong = "pong";
// another connection with this daemon_id took over
export const RelayCloseReplaced = 4000;
// the relay key expired or was revoked
export const RelayCloseKeyEnded = 4001;
// another install holds this daemon_id
export const RelayCloseMachineTaken = 4009;
export const RelayFrameLimit = 16 << 20;
// RelayMachineTaken is the error a dial or close gives for RelayCloseMachineTaken.
export const RelayMachineTaken = "machine_id_taken";

export type RelayFrameType =
	| typeof RelayHTTPRequest
	| typeof RelayHTTPResponse
	| typeof RelayStreamRequest
	| typeof RelayStreamCancel
	| typeof RelayStreamStart
	| typeof RelayStreamChunk
	| typeof RelayStreamEnd
	| typeof RelayMachineHello
	| typeof RelayMachineHelloAck
	| typeof RelayMachineList
	| typeof RelayMachineRequest
	| typeof RelayMachineResponse
	| typeof RelayRemoteRequest
	| typeof RelayPush
	| typeof RelayPushResult
	| typeof RelayPing
	| typeof RelayPong;
