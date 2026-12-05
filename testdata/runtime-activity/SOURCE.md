# Synthetic native metadata fixtures

`metadata-events-v1.json` is the unchanged `client-events.json` handoff from
reviewed daemon source f76e1a0b895e1ce1738053f615c3eef41114fbed (PR959), based on
`daemon-go/proto/tool_activity.go` and its canonical source-derived goldens.
It contains 30 synthetic flat-root examples for exact 0.172/0.174 normalizer
contracts and journal markers. It is not a provider recording, installed-runtime
capture, rollout, or completeness proof. Labels and identities are synthetic.

The server rejects duplicate keys at authenticated admission and reserializes
canonical typed journal entries. Native keyed decoding checks the exact metadata
field set, required nullable presence/types, profile and recomputed state; it does
not independently claim raw duplicate-key rejection.
