package state

import (
	"context"
	"testing"
)

type bareAckTerminal struct{ kind, stage, status, from, reason string }

func TestBareAckForOutboundRequiresConsistentTerminalEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []bareAckTerminal
		want bool
	}{
		{name: "accepted", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", "ack"}}, want: true},
		{name: "identical replay", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", "ack"}, {"ask", "closed", "ok", "human", "ack"}}, want: true},
		{name: "acked only", rows: []bareAckTerminal{{"ask", "acked", "ok", "human", "ack"}}},
		{name: "wrong asker", rows: []bareAckTerminal{{"ask", "closed", "ok", "other", "ack"}}},
		{name: "missing asker", rows: []bareAckTerminal{{"ask", "closed", "ok", "", "ack"}}},
		{name: "wrong kind", rows: []bareAckTerminal{{"notify", "closed", "ok", "human", "ack"}}},
		{name: "failed closure", rows: []bareAckTerminal{{"ask", "closed", "fail", "human", "ack"}}},
		{name: "declined", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", "declined"}}},
		{name: "missing reason", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", ""}}},
		{name: "conflicting reason", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", "ack"}, {"ask", "closed", "ok", "human", "cancelled"}}},
		{name: "conflicting asker", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", "ack"}, {"ask", "closed", "ok", "other", "ack"}}},
		{name: "conflicting kind", rows: []bareAckTerminal{{"ask", "closed", "ok", "human", "ack"}, {"notify", "closed", "ok", "human", "ack"}}},
		{name: "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInboxStore(t)
			ctx := context.Background()
			for _, r := range tc.rows {
				if err := s.RecordTrace(ctx, "cid", r.kind, r.stage, r.status, "", "delegated-holder", r.from, map[string]any{"close_reason": r.reason}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.HasBareAckForOutbound(ctx, "cid", "human")
			if err != nil || got != tc.want {
				t.Fatalf("got %v,%v want %v", got, err, tc.want)
			}
			if got, err = s.HasBareAckForOutbound(ctx, "different", "human"); err != nil || got {
				t.Fatalf("foreign CID %v %v", got, err)
			}
			if got, err = s.HasBareAckForOutbound(ctx, "cid", ""); err != nil || got {
				t.Fatalf("empty asker %v %v", got, err)
			}
		})
	}
}

func TestBareAckMalformedLedgerAndReadFailure(t *testing.T) {
	s := newInboxStore(t)
	ctx := context.Background()
	if err := s.RecordTrace(ctx, "cid", "ask", "closed", "ok", "", "holder", "human", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE delivery_traces SET detail_json = '{invalid' WHERE trace_id = 'cid'`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.HasBareAckForOutbound(ctx, "cid", "human"); err != nil || got {
		t.Fatalf("malformed evidence %v %v", got, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HasBareAckForOutbound(ctx, "cid", "human"); err == nil {
		t.Fatal("closed DB read must fail")
	}
}
