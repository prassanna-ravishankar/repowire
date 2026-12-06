package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/state"
)

func TestSweepLostBareAckWithoutAnswer(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	item := &state.InboxItem{ID: "legacy-send", Direction: state.InboxOut, Kind: "ask", TraceID: "bare-ack", TraceKind: "ask", CorrelationID: "bare-ack", FromPeerID: string(f.human.PeerID), ToPeerID: string(f.alpha.PeerID), Text: "fixture", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := f.store.InsertInboxItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	// A delegated holder may differ from the original recipient. Canonical
	// asker and accepted closure, not recipient names, establish this proof.
	if err := f.store.RecordTrace(ctx, item.CorrelationID, "ask", "closed", "ok", "", string(f.beta.PeerID), item.FromPeerID, map[string]any{"close_reason": "ack"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.inbox.SweepLost(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.InboxItem(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Resolution != OutcomeAnswered {
		t.Fatalf("bare ack resolution = %q, want answered", got.Resolution)
	}
}

// Embed the real store and fail only the new evidence read; SweepLost itself
// still reads and resolves disposable SQLite inbox records.
type bareAckReadFailure struct {
	InboxStore
	calls int
}

func (s *bareAckReadFailure) HasBareAckForOutbound(context.Context, string, string) (bool, error) {
	s.calls++
	return false, errors.New("fixture ledger unavailable")
}

func TestSweepLostBareAckPreservesPriorityAndReadFailure(t *testing.T) {
	for _, scenario := range []string{"evidence error", "inbound answer", "open tracker", "already lost"} {
		t.Run(scenario, func(t *testing.T) {
			f := newInboxFixture(t, config.HumanConfig{})
			ctx := context.Background()
			cid := "cid"
			if scenario == "open tracker" {
				var err error
				cid, err = f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.human.PeerID, ToPeerID: f.alpha.PeerID, Text: "fixture"})
				if err != nil {
					t.Fatal(err)
				}
			}
			item := &state.InboxItem{ID: "out", Direction: state.InboxOut, Kind: "ask", TraceID: cid, TraceKind: "ask", CorrelationID: cid, FromPeerID: string(f.human.PeerID), ToPeerID: string(f.alpha.PeerID), Text: "fixture"}
			if err := f.store.InsertInboxItem(ctx, item); err != nil {
				t.Fatal(err)
			}
			if scenario == "inbound answer" {
				if err := f.store.InsertInboxItem(ctx, &state.InboxItem{ID: "answer", Direction: state.InboxIn, Kind: "answer", CorrelationID: cid, Text: "recorded answer"}); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "already lost" {
				if _, err := f.store.ResolveInboxItem(ctx, item.ID, ResolutionLost, "daemon", "historical"); err != nil {
					t.Fatal(err)
				}
			}
			before, err := f.store.InboxItem(ctx, item.ID)
			if err != nil {
				t.Fatal(err)
			}
			// The mail model's one-time step ran before (an upgraded store):
			// this is the lost sweep, over asks the human opened since.
			if err := f.store.MarkOnceDone(ctx, humanSendsToMailStep); err != nil {
				t.Fatal(err)
			}
			fail := &bareAckReadFailure{InboxStore: f.store}
			f.inbox.store = fail
			_, err = f.inbox.SweepLost(ctx)
			got, readErr := f.store.InboxItem(ctx, item.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if scenario == "evidence error" {
				if err == nil || fail.calls != 1 || !reflect.DeepEqual(before, got) {
					t.Fatalf("read error changed target: err=%v calls=%d before=%+v after=%+v", err, fail.calls, before, got)
				}
			} else {
				if err != nil || fail.calls != 0 {
					t.Fatalf("priority failed err=%v calls=%d", err, fail.calls)
				}
				if scenario == "inbound answer" {
					if got.Resolution != OutcomeAnswered {
						t.Fatal(got.Resolution)
					}
				} else if !reflect.DeepEqual(before, got) {
					t.Fatal("existing/open record changed")
				}
			}
		})
	}
}

func TestSweepLostBareAckFallbackAndFirstWins(t *testing.T) {
	for _, reason := range []string{"ack", "declined", "cancelled", "expired", ""} {
		name := reason
		if name == "" {
			name = "missing ledger"
		}
		t.Run(name, func(t *testing.T) {
			f := newInboxFixture(t, config.HumanConfig{})
			ctx := context.Background()
			item := &state.InboxItem{ID: "out", Direction: state.InboxOut, Kind: "ask", TraceID: "cid", TraceKind: "ask", CorrelationID: "cid", FromPeerID: string(f.human.PeerID), ToPeerID: string(f.alpha.PeerID), Text: "fixture"}
			if err := f.store.InsertInboxItem(ctx, item); err != nil {
				t.Fatal(err)
			}
			if reason != "" {
				if err := f.store.RecordTrace(ctx, "cid", "ask", "closed", "ok", "", "holder", item.FromPeerID, map[string]any{"close_reason": reason}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.inbox.SweepLost(ctx); err != nil {
				t.Fatal(err)
			}
			first, err := f.store.InboxItem(ctx, item.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := ResolutionLost
			if reason == "ack" {
				want = OutcomeAnswered
			}
			if first.Resolution != want {
				t.Fatalf("got %s want %s", first.Resolution, want)
			}
			if _, err := f.inbox.SweepLost(ctx); err != nil {
				t.Fatal(err)
			}
			second, err := f.store.InboxItem(ctx, item.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first, second) {
				t.Fatal("second sweep rewrote settled outcome")
			}
		})
	}
}
