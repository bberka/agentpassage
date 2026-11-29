package usage

import (
	"math"
	"testing"
	"time"
)

func TestTrackerPersistenceAndAggregations(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 5, 10, 14, 30, 0, 0, time.UTC)

	trk := New(dir)
	trk.Record(Record{Time: now.Add(-30 * time.Minute), Account: "agy/a", Backend: "agy", Model: "gemini-4-neon", Endpoint: "/v1/chat/completions", Status: 200, DurationMs: 400, PromptTokens: 100, CompletionTokens: 50})
	trk.Record(Record{Time: now.Add(-10 * time.Minute), Account: "agy/b", Backend: "agy", Model: "gemini-4-neon", Endpoint: "/v1/chat/completions", Status: 200, DurationMs: 200, PromptTokens: 60, CompletionTokens: 40})
	trk.Record(Record{Time: now.Add(-2 * time.Minute), Account: "deepseek/default", Backend: "deepseek", Model: "deepseek-chat", Endpoint: "/v1/messages", Status: 502, DurationMs: 100})
	if err := trk.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-open tracker from disk to verify JSONL persistence
	trk2 := New(dir)
	defer trk2.Close()
	sum := trk2.SummaryAt(now)
	if sum.TotalRequests != 3 || sum.SuccessRequests != 2 || sum.ErrorRequests != 1 {
		t.Fatalf("unexpected totals: %+v", sum)
	}
	if sum.TotalTokens != 250 || sum.PromptTokens != 160 || sum.CompletionTokens != 90 {
		t.Fatalf("unexpected token totals: %+v", sum)
	}
	if len(sum.ByAccount) != 3 || len(sum.ByModel) != 2 {
		t.Fatalf("unexpected breakdown counts: accts=%d models=%d", len(sum.ByAccount), len(sum.ByModel))
	}
	if sum.ByModel[0].Model != "gemini-4-neon" || sum.ByModel[0].Requests != 2 {
		t.Fatalf("expected gemini-4-neon top model, got %+v", sum.ByModel)
	}
	if len(sum.Hourly24h) != 24 || len(sum.Daily14d) != 14 {
		t.Fatalf("unexpected bucket lengths: hourly=%d daily=%d", len(sum.Hourly24h), len(sum.Daily14d))
	}
}

func TestKeySpendSurvivesRename(t *testing.T) {
	dayStart := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

	trk := New("")
	defer trk.Close()
	trk.Record(Record{Time: at, Model: "claude/sonnet", APIKey: "old", APIKeyID: "k1", PromptTokens: 1000, TotalTokens: 1000})

	// A rename keeps the ID, so spend is still found under the new name.
	day, month := trk.KeySpend("k1", "new", dayStart, monthStart)
	if math.Abs(day-0.002) > 1e-9 || math.Abs(month-0.002) > 1e-9 {
		t.Fatalf("renamed key spend = %v/%v, want 0.002/0.002", day, month)
	}

	// A legacy record (no ID) still matches a key that kept its name.
	legacy := New("")
	defer legacy.Close()
	legacy.Record(Record{Time: at, Model: "claude/sonnet", APIKey: "old", PromptTokens: 1000, TotalTokens: 1000})
	day, month = legacy.KeySpend("k1", "old", dayStart, monthStart)
	if math.Abs(day-0.002) > 1e-9 || math.Abs(month-0.002) > 1e-9 {
		t.Fatalf("legacy key spend = %v/%v, want 0.002/0.002", day, month)
	}
}

func TestMonthlySpendCountsPastTheRingBuffer(t *testing.T) {
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)

	trk := New("")
	defer trk.Close()
	const n = maxInMemoryRecords + 50
	for range n {
		trk.Record(Record{Time: at, Model: "claude/sonnet", APIKey: "k", APIKeyID: "k", PromptTokens: 1000, TotalTokens: 1000})
	}
	if len(trk.records) != maxInMemoryRecords {
		t.Fatalf("ring buffer holds %d records, want %d (trimmed)", len(trk.records), maxInMemoryRecords)
	}
	// Each record costs $0.002; a full month must count every one, not just
	// the last maxInMemoryRecords.
	want := float64(n) * 0.002
	day, month := trk.KeySpend("k", "k", dayStart, monthStart)
	if math.Abs(month-want) > 1e-9 || math.Abs(day-want) > 1e-9 {
		t.Fatalf("spend = %v day / %v month, want %v", day, month, want)
	}
}
