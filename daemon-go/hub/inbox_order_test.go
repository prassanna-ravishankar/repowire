package hub

import (
	"fmt"
	"strings"
	"testing"
)

// Notifies sent back to back list in send order in the conversation, at
// Direct and All, every time (#844: same-millisecond items used to order by
// their random ids).
func TestBurstListsInSendOrder(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	var want []string
	for i := 0; i < 25; i++ {
		text := fmt.Sprintf("n%02d", i)
		want = append(want, text)
		postJSON(t, alpha.srv.URL+"/notify", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": text}).Body.Close()
	}
	for _, zoom := range []string{"direct", "all"} {
		conv := decodeBody(t, httpGet(t, alpha.srv.URL+"/conversation?peer="+string(carol.id)+"&zoom="+zoom+"&limit=200"))
		var got []string
		for _, raw := range anyList(conv["items"]) {
			it, _ := raw.(map[string]any)
			if ex, _ := it["excerpt"].(string); strings.HasPrefix(ex, "n") && len(ex) == 3 && it["source"] == "inbox" {
				got = append(got, ex)
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s order = %v", zoom, got)
		}
	}
}
