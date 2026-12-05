package hub

// Attachment metadata is enriched only on owner Direct responses. It is not
// added to conversation.Item's shared/public serialization or used to open files.
import (
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

const attachmentMetadataBudget = 32 * 1024
const attachmentScanBudget = 1024
const attachmentPageLimit = 200
const attachmentSafeInteger = 9007199254740991

type attachmentProjection struct {
	Version int    `json:"version"`
	Scope   string `json:"scope"`
	Status  string `json:"status"`
}
type attachmentOrigin struct {
	State string `json:"state"`
}
type attachmentMetadata struct {
	Slot        int                          `json:"slot"`
	ID          string                       `json:"attachment_id,omitempty"`
	Filename    string                       `json:"filename,omitempty"`
	ContentType string                       `json:"content_type,omitempty"`
	Size        *int64                       `json:"size,omitempty"`
	Limited     bool                         `json:"metadata_limited"`
	Origin      attachmentOrigin             `json:"storage_origin"`
	LocalOpen   *attachmentBindingDescriptor `json:"local_open_binding,omitempty"`
}
type attachmentEvidence struct {
	Status     string               `json:"status"`
	References []attachmentMetadata `json:"references"`
	Omitted    *int                 `json:"omitted_count,omitempty"`
}
type attachmentPageEvidence struct {
	Projection attachmentProjection
	Items      []attachmentEvidence
}

func attachmentNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := strconv.ParseInt(string(n), 10, 64)
		return i, err == nil && i >= 0 && i <= attachmentSafeInteger
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > attachmentSafeInteger || math.Trunc(n) != n {
			return 0, false
		}
		return int64(n), true
	case int:
		return int64(n), n >= 0 && uint64(n) <= attachmentSafeInteger
	case int64:
		return n, n >= 0 && n <= attachmentSafeInteger
	default:
		return 0, false
	}
}
func attachmentString(v any, limit int, identity bool) (string, bool) {
	s, ok := v.(string)
	if !ok || !utf8.ValidString(s) {
		return "", true
	}
	if identity && s == "" {
		return "", true
	}
	if len(s) <= limit {
		return s, false
	}
	if identity {
		return "", true
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}
func attachmentMetadataOf(raw map[string]any, slot int, storeID string) (attachmentMetadata, bool) {
	out := attachmentMetadata{Slot: slot, Origin: attachmentOrigin{"unknown"}}
	for _, field := range []struct {
		key      string
		limit    int
		identity bool
		dest     *string
	}{{"id", 128, true, &out.ID}, {"filename", 256, false, &out.Filename}, {"content_type", 128, false, &out.ContentType}} {
		if v, exists := raw[field.key]; exists {
			s, limited := attachmentString(v, field.limit, field.identity)
			*field.dest = s
			out.Limited = out.Limited || limited
		}
	}
	if v, exists := raw["size"]; exists {
		if n, ok := attachmentNumber(v); ok {
			out.Size = &n
		} else {
			out.Limited = true
		}
	}
	if rawBinding, exists := raw["binding"]; exists {
		binding, ok := rawBinding.(map[string]any)
		if ok {
			version, valid := attachmentNumber(binding["version"])
			instance, _ := binding["instance_id"].(string)
			store, _ := binding["store_id"].(string)
			if valid && version == 1 && canonicalAttachmentUUID(instance) && canonicalAttachmentUUID(store) && instance == out.ID && storeID != "" && store == storeID {
				out.LocalOpen = &attachmentBindingDescriptor{1, store, instance}
			} else {
				out.Limited = true
			}
		} else {
			out.Limited = true
		}
	}
	return out, out.ID != "" || out.Filename != "" || out.ContentType != "" || out.Size != nil
}
func attachmentJSONSize(v any) int { b, _ := json.Marshal(v); return len(b) }

func projectAttachmentEvidence(items []conversation.Item, sources map[string]state.InboxItem, storeID string) *attachmentPageEvidence {
	p := &attachmentPageEvidence{Projection: attachmentProjection{1, "loaded_direct_items", "complete"}, Items: make([]attachmentEvidence, len(items))}
	// Reserve worst-case wrappers/counts before adding references. Actual JSON is
	// checked again by tests; punctuation and field names are included in budget.
	reserved := attachmentJSONSize(p.Projection) + len(`"attachment_projection":,"attachment_evidence":`)*len(items)
	for i := range items {
		count := int(attachmentSafeInteger)
		p.Items[i] = attachmentEvidence{"unavailable", []attachmentMetadata{}, nil}
		reserve := attachmentEvidence{"unavailable", []attachmentMetadata{}, &count}
		reserved += attachmentJSONSize(reserve)
	}
	scans, emitted, used := 0, 0, reserved
	for i, item := range items {
		src, ok := sources[item.ID]
		if !ok || item.Source != "inbox" {
			p.Projection.Status = "limited"
			continue
		}
		ev := &p.Items[i]
		ev.Status = "complete"
		omitted := len(src.Attachments)
		ev.Omitted = &omitted
		for slot, raw := range src.Attachments {
			if scans >= attachmentScanBudget || emitted >= attachmentPageLimit || len(ev.References) >= 10 {
				break
			}
			scans++
			ref, usable := attachmentMetadataOf(raw, slot, storeID)
			if !usable {
				continue
			}
			cost := attachmentJSONSize(ref) + 1
			if used+cost > attachmentMetadataBudget && ref.LocalOpen != nil {
				ref.LocalOpen = nil
				ref.Limited = true
				cost = attachmentJSONSize(ref) + 1
			}
			if used+cost > attachmentMetadataBudget {
				break
			}
			ev.References = append(ev.References, ref)
			used += cost
			emitted++
			omitted--
			if ref.Limited {
				ev.Status = "limited"
			}
		}
		if omitted > 0 {
			ev.Status = "limited"
		}
		if ev.Status != "complete" {
			p.Projection.Status = "limited"
		}
	}
	return p
}

func marshalAttachmentConversation(r ConversationResponse) ([]byte, error) {
	type plain ConversationResponse
	type enriched struct {
		conversation.Item
		Evidence attachmentEvidence `json:"attachment_evidence"`
	}
	items := make([]enriched, len(r.Items))
	for i, it := range r.Items {
		items[i] = enriched{it, r.attachmentEvidence.Items[i]}
	}
	// Item implements MarshalJSON, so embedding it would swallow Evidence. Marshal
	// its existing shape first, preserving structured remote identity, then add it.
	raw := make([]map[string]json.RawMessage, len(items))
	for i, it := range items {
		b, err := json.Marshal(it.Item)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &raw[i]); err != nil {
			return nil, err
		}
		raw[i]["attachment_evidence"], err = json.Marshal(it.Evidence)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(struct {
		plain
		Remote     *proto.RemoteRef             `json:"remote,omitempty"`
		Items      []map[string]json.RawMessage `json:"items"`
		Projection attachmentProjection         `json:"attachment_projection"`
	}{plain(r), proto.Remote(r.Peer), raw, r.attachmentEvidence.Projection})
}
