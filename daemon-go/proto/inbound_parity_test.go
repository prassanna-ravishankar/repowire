package proto

import (
	"encoding/json"
	"os"
	"testing"
)

// inbound_parity.json pins the delivered text every transport renders: the
// hooks and codex bridge (Go), ACP (Go) and the channel server (TypeScript,
// cli/assets/channel/daemon-session.test.ts reads the same file). A turn
// verifies only when its runtime received exactly this (#692).
// UPDATE_PARITY=1 rewrites the expected text from this renderer.
type parityCase struct {
	Name          string           `json:"name"`
	From          string           `json:"from"`
	FromRole      string           `json:"from_role,omitempty"`
	To            string           `json:"to,omitempty"`
	Type          string           `json:"type"`
	CorrelationID string           `json:"correlation_id,omitempty"`
	MessageID     string           `json:"message_id,omitempty"`
	Text          string           `json:"text"`
	Attachments   []map[string]any `json:"attachments,omitempty"`
	Recall        string           `json:"recall,omitempty"`
	Want          string           `json:"want"`
}

func (c parityCase) render() string {
	body := c.Text + FormatAttachments(c.Attachments)
	return FormatInbound(c.From, c.FromRole, c.To, c.Type, c.CorrelationID, c.MessageID, body) + RecallBlock(c.Recall)
}

func TestInboundParityFixture(t *testing.T) {
	const path = "testdata/inbound_parity.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []parityCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_PARITY") == "1" {
		for i := range cases {
			cases[i].Want = cases[i].render()
		}
		out, _ := json.MarshalIndent(cases, "", "  ")
		if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, c := range cases {
		if got := c.render(); got != c.Want {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, c.Want)
		}
	}
}
