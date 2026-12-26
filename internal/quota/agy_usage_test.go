package quota

import (
	"testing"
	"time"
)

func TestParseAgyUsageSubcommandOutput(t *testing.T) {
	raw := []byte(`{"conversation_id":"","status":"SUCCESS","duration_seconds":0,"num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-26T22:45:19Z"},{"id":"gemini-5h","window":"5h","disabled":true,"remaining_fraction":0.98}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":0.25,"reset_time":"2026-12-26T18:53:36Z"},{"id":"3p-5h","window":"5h","disabled":true,"remaining_fraction":1}]}]}}}`)
	q, err := ParseAgyUsageOutput(raw, time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ParseAgyUsageOutput: %v", err)
	}
	if q.Source != "agy-live" || len(q.Groups) != 2 {
		t.Fatalf("unexpected source/groups: %+v", q)
	}
}

func TestIsAgyUnknownUsageSubcmd(t *testing.T) {
	if !isAgyUnknownUsageSubcmd([]byte("Error: unknown command \"usage\"")) {
		t.Fatal("expected unknown command to trigger fallback")
	}
	if isAgyUnknownUsageSubcmd([]byte("authentication expired")) {
		t.Fatal("auth failure must not trigger fallback")
	}
}
