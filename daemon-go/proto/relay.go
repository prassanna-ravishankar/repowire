package proto

// The relay tunnel protocol: JSON frames over the WebSocket between the hosted
// relay (relayserver) and a daemon's relay client (relay). This file is the
// one list of them; relay-native's TypeScript types are generated from it
// (relay_ts_test.go), so the two relays cannot drift apart.
//
// Untyped constants: frames are decoded into map[string]any, and an untyped
// constant compares equal to the string held there.
const (
	// Relay -> daemon: a tunnelled HTTP request and its daemon -> relay answer.
	RelayHTTPRequest  = "http_request"
	RelayHTTPResponse = "http_response"
	// Relay -> daemon: open or cancel a streamed request (an event stream).
	RelayStreamRequest = "http_stream_request"
	RelayStreamCancel  = "http_stream_cancel"
	// Daemon -> relay: a stream's head, body chunks and end.
	RelayStreamStart = "http_stream_start"
	RelayStreamChunk = "http_stream_chunk"
	RelayStreamEnd   = "http_stream_end"
	// Cross-machine: a daemon announces itself, lists its tenant's machines,
	// and asks another machine (re-issued by the relay under its own id).
	RelayMachineHello    = "machine_hello"
	RelayMachineHelloAck = "machine_hello_ack"
	RelayMachineList     = "machine_list"
	RelayMachineRequest  = "machine_request"
	RelayMachineResponse = "machine_response"
	// Relay -> daemon: another machine's machine_request, re-issued under a
	// relay-minted request_id with from_machine set; answered by http_response.
	RelayRemoteRequest = "remote_request"
	// Daemon -> relay: a push notification to send; relay -> daemon: its result.
	RelayPush       = "push"
	RelayPushResult = "push_result"
	// Relay -> daemon keepalive and its answer.
	RelayPing = "ping"
	RelayPong = "pong"
)

// RelayFrames lists every frame type above, for generators and tests.
var RelayFrames = []string{
	RelayHTTPRequest, RelayHTTPResponse,
	RelayStreamRequest, RelayStreamCancel, RelayStreamStart, RelayStreamChunk, RelayStreamEnd,
	RelayMachineHello, RelayMachineHelloAck, RelayMachineList, RelayMachineRequest, RelayMachineResponse, RelayRemoteRequest,
	RelayPush, RelayPushResult,
	RelayPing, RelayPong,
}

// Relay WebSocket close codes and limits.
const (
	RelayCloseReplaced     = 4000 // another connection with this daemon_id took over
	RelayCloseKeyEnded     = 4001 // the relay key expired or was revoked
	RelayCloseMachineTaken = 4009 // another install holds this daemon_id
	RelayFrameLimit        = 16 << 20
	// RelayMachineTaken is the error a dial or close gives for RelayCloseMachineTaken.
	RelayMachineTaken = "machine_id_taken"
)
