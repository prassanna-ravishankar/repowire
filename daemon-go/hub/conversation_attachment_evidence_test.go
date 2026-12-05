package hub

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

func TestAttachmentEvidenceBoundedMetadata(t *testing.T) {
	items := []conversation.Item{{ID: "a", Source: "inbox"}, {ID: "b", Source: "inbox"}, {ID: "turn", Source: "turn"}}
	sources := map[string]state.InboxItem{"a": {Attachments: []map[string]any{
		{"id": "same", "filename": "report.pdf", "size": float64(0), "path": "/private/never", "storage_origin": map[string]any{"state": "verified"}},
		nil,
		{"id": strings.Repeat("x", 129), "filename": strings.Repeat("界", 100), "size": true},
	}}, "b": {}}
	p := projectAttachmentEvidence(items, sources, "")
	a := p.Items[0]
	if a.Status != "limited" || *a.Omitted != 1 || len(a.References) != 2 || a.References[1].Slot != 2 {
		t.Fatalf("unexpected evidence shape")
	}
	if a.References[0].Size == nil || *a.References[0].Size != 0 || a.References[0].Origin.State != "unknown" {
		t.Fatal("size/origin")
	}
	r := a.References[1]
	if r.ID != "" || len(r.Filename) > 256 || r.Size != nil || !r.Limited {
		t.Fatal("identity/display limits")
	}
	if p.Items[1].Status != "complete" || p.Items[1].References == nil || p.Items[2].Status != "unavailable" || p.Items[2].Omitted != nil {
		t.Fatal("empty versus unsupported")
	}
	b, _ := json.Marshal(ConversationResponse{Items: items, attachmentEvidence: p})
	if strings.Contains(string(b), "/private") || strings.Contains(string(b), "verified") {
		t.Fatal("private/unattested data escaped")
	}
	var wire map[string]any
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire["items"].([]any)) != 3 || wire["attachment_projection"] == nil {
		t.Fatal("response enrichment lost items/capability")
	}
	plain, _ := json.Marshal(items[0])
	if strings.Contains(string(plain), "attachment_evidence") {
		t.Fatal("common item serialization changed")
	}
	legacy, _ := json.Marshal(ConversationResponse{Items: items})
	if strings.Contains(string(legacy), "attachment_projection") || strings.Contains(string(legacy), "attachment_evidence") {
		t.Fatal("unenriched consumer disclosed metadata")
	}
}
func TestAttachmentEvidencePageBudget(t *testing.T) {
	items := make([]conversation.Item, 200)
	sources := map[string]state.InboxItem{}
	for i := range items {
		id := strings.Repeat("a", i+1)
		items[i] = conversation.Item{ID: id, Source: "inbox"}
		raw := make([]map[string]any, 100)
		for j := range raw {
			raw[j] = map[string]any{"id": "id", "filename": strings.Repeat("<", 256), "content_type": strings.Repeat("界", 40)}
		}
		sources[id] = state.InboxItem{Attachments: raw}
	}
	p := projectAttachmentEvidence(items, sources, "")
	total := attachmentJSONSize(p.Projection)
	count := 0
	for _, ev := range p.Items {
		total += attachmentJSONSize(ev) + len(`"attachment_evidence":`)
		count += len(ev.References)
		if ev.Status == "complete" {
			t.Fatal("unexamined entries advertised complete")
		}
	}
	if total > attachmentMetadataBudget || count > 200 || p.Projection.Status != "limited" {
		t.Fatalf("budget total=%d count=%d", total, count)
	}
}
func TestAttachmentEvidenceNumbersAndStrings(t *testing.T) {
	for _, v := range []any{true, -1, 1.5, math.Inf(1), math.NaN(), float64(9007199254740992), "3", json.Number("1.2")} {
		if _, ok := attachmentNumber(v); ok {
			t.Fatalf("invalid numeric accepted (%T)", v)
		}
	}
	for _, v := range []any{0, int64(2), float64(3), json.Number("4")} {
		if _, ok := attachmentNumber(v); !ok {
			t.Fatalf("valid numeric rejected (%T)", v)
		}
	}
	if s, limited := attachmentString(string([]byte{0xff}), 128, true); s != "" || !limited {
		t.Fatal("invalid UTF8 repaired")
	}
}
func TestAttachmentEvidenceScanBudget(t *testing.T) {
	raw := make([]map[string]any, attachmentScanBudget+1)
	raw[len(raw)-1] = map[string]any{"id": "not-scanned"}
	p := projectAttachmentEvidence([]conversation.Item{{ID: "a", Source: "inbox"}}, map[string]state.InboxItem{"a": {Attachments: raw}}, "")
	if len(p.Items[0].References) != 0 || p.Items[0].Status != "limited" || *p.Items[0].Omitted != len(raw) {
		t.Fatal("scan bound/omission")
	}
}

func TestAttachmentEvidenceLocalBindingIdentityAndBudget(t *testing.T) {
	store := "6d3c1dca-61d2-4d85-9846-b85a36fd7d41"
	id := "5020c0fe-5501-45f0-bc35-f4be899a22ea"
	raw := map[string]any{"id": id, "filename": "report.txt", "binding": map[string]any{"version": float64(1), "store_id": store, "instance_id": id}}
	ref, ok := attachmentMetadataOf(raw, 0, store)
	if !ok || ref.LocalOpen == nil || ref.Origin.State != "unknown" {
		t.Fatal("candidate descriptor")
	}
	for _, change := range []map[string]any{{"version": float64(2), "store_id": store, "instance_id": id}, {"version": float64(1), "store_id": store, "instance_id": "0c2bf516-3c84-4353-bef0-7f716e76c712"}} {
		raw["binding"] = change
		r, _ := attachmentMetadataOf(raw, 0, store)
		if r.LocalOpen != nil || !r.Limited {
			t.Fatal("invalid descriptor not omitted")
		}
	}
	raw["binding"] = map[string]any{"version": float64(1), "store_id": store, "instance_id": id}
	r, _ := attachmentMetadataOf(raw, 0, "")
	if r.LocalOpen != nil || !r.Limited {
		t.Fatal("foreign descriptor allowed")
	}
	items := make([]conversation.Item, 200)
	sources := map[string]state.InboxItem{}
	for i := range items {
		key := strings.Repeat("k", i+1)
		items[i] = conversation.Item{ID: key, Source: "inbox"}
		sources[key] = state.InboxItem{Attachments: []map[string]any{raw}}
	}
	p := projectAttachmentEvidence(items, sources, store)
	total := attachmentJSONSize(p.Projection)
	for _, e := range p.Items {
		total += attachmentJSONSize(e) + len(`"attachment_evidence":`)
	}
	if total > attachmentMetadataBudget || p.Projection.Status != "limited" {
		t.Fatal("descriptor excluded from budget")
	}
}
