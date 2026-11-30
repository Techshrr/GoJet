package links

import (
	"encoding/json"
	"testing"
)

func TestEmptyBehaviorRemainsArray(t *testing.T) {
	_, routing, ab, _, err := normalizeBehavior("https://example.com/", nil, nil)
	if err != nil { t.Fatal(err) }
	for name, value := range map[string]any{"routing": routing, "ab": ab} {
		raw, err := json.Marshal(value)
		if err != nil || string(raw) != "[]" { t.Fatalf("%s: %s, %v", name, raw, err) }
	}
}

func TestLegacyNullLinkAndHistoryReturnArrays(t *testing.T) {
	var legacy Link
	if err := json.Unmarshal([]byte(`{"id":1,"routing":null,"ab":null}`), &legacy); err != nil { t.Fatal(err) }
	history, err := publicHistory([]LinkVersion{{Snapshot: json.RawMessage(`{"id":1,"routing":null,"ab":null}`)}})
	if err != nil { t.Fatal(err) }
	for _, view := range []map[string]any{publicLink(legacy), history[0]["snapshot"].(map[string]any)} {
		for _, key := range []string{"routing", "ab"} {
			raw, _ := json.Marshal(view[key])
			if string(raw) != "[]" { t.Fatalf("%s: %s", key, raw) }
		}
	}
}
