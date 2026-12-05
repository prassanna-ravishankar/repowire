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

## Private result preview v2 semantic fixtures

`result-preview-v2.json` projects all 26 cases from daemon source commit
`f6ad1561bb21e7b87b512c0aff18bef2c1d4b963`,
`daemon-go/proto/testdata/tool-result-v2.json`. Only the expected observation,
state and kind are copied; source arguments/formal errors are not included.
These are synthetic source-derived semantic examples before Go's final escaped
JSON rebound, not provider recordings or admitted flat event captures.

Native validation enforces decoded field sets, nullability, relations and UTF-8
text bounds. Go's canonical escaped observation/newline (20 KiB) and actual flat
root (24 KiB) caps, canonical integer spellings and duplicate-key rejection are
authenticated daemon-admission guarantees. Foundation is not a second raw JSON
validator; Swift JSONEncoder size is not claimed to reproduce Go escaping.
The existing native shared window counts its actual stored encoded bytes.
