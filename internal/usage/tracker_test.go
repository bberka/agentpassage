package usage

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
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

// TestCacheTokenAggregation checks that input, output, cache-hit and
// cache-write tokens stay separate on the summary, every breakdown bucket and
// the time series, and that the cache hit rate follows the prompt total.
func TestCacheTokenAggregation(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	trk := New("")
	defer trk.Close()
	trk.Record(Record{Time: now, Account: "agy/a", Backend: "agy", Model: "claude-sonnet-5-5", APIKey: "team", Project: "apx", Status: 200, PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 400, CacheWriteTokens: 50})
	trk.Record(Record{Time: now, Account: "agy/a", Backend: "agy", Model: "claude-sonnet-5-5", APIKey: "team", Project: "apx", Status: 200, PromptTokens: 500, CompletionTokens: 100, CacheReadTokens: 500})

	sum := trk.SummaryAt(now)
	if sum.PromptTokens != 1500 || sum.CompletionTokens != 300 {
		t.Fatalf("input/output = %d/%d, want 1500/300", sum.PromptTokens, sum.CompletionTokens)
	}
	if sum.CacheReadTokens != 900 || sum.CacheWriteTokens != 50 {
		t.Fatalf("cache = %d read / %d write, want 900/50", sum.CacheReadTokens, sum.CacheWriteTokens)
	}
	// TotalTokens stays the input + output sum clients read.
	if sum.TotalTokens != 1800 {
		t.Fatalf("total tokens = %d, want 1800", sum.TotalTokens)
	}
	if math.Abs(sum.CacheHitRate-60) > 1e-9 {
		t.Fatalf("cache hit rate = %v, want 60", sum.CacheHitRate)
	}

	check := func(name string, prompt, completion, read, write int, rate float64) {
		t.Helper()
		if prompt != 1500 || completion != 300 || read != 900 || write != 50 {
			t.Errorf("%s tokens = %d in / %d out / %d read / %d write, want 1500/300/900/50", name, prompt, completion, read, write)
		}
		if math.Abs(rate-60) > 0.5 {
			t.Errorf("%s hit rate = %v, want 60", name, rate)
		}
	}
	if len(sum.ByAccount) != 1 || len(sum.ByModel) != 1 || len(sum.ByKey) != 1 || len(sum.ByProject) != 1 {
		t.Fatalf("breakdown sizes = %d/%d/%d/%d, want 1 each", len(sum.ByAccount), len(sum.ByModel), len(sum.ByKey), len(sum.ByProject))
	}
	a := sum.ByAccount[0]
	check("account", a.PromptTokens, a.CompletionTokens, a.CacheReadTokens, a.CacheWriteTokens, a.CacheHitRate)
	m := sum.ByModel[0]
	check("model", m.PromptTokens, m.CompletionTokens, m.CacheReadTokens, m.CacheWriteTokens, m.CacheHitRate)
	k := sum.ByKey[0]
	check("key", k.PromptTokens, k.CompletionTokens, k.CacheReadTokens, k.CacheWriteTokens, k.CacheHitRate)
	p := sum.ByProject[0]
	check("project", p.PromptTokens, p.CompletionTokens, p.CacheReadTokens, p.CacheWriteTokens, p.CacheHitRate)

	// Both records fall in the current hour and day bucket.
	hour := sum.Hourly24h[23]
	check("hourly bucket", hour.PromptTokens, hour.CompletionTokens, hour.CacheReadTokens, hour.CacheWriteTokens, hour.CacheHitRate)
	day := sum.Daily14d[13]
	check("daily bucket", day.PromptTokens, day.CompletionTokens, day.CacheReadTokens, day.CacheWriteTokens, day.CacheHitRate)

	// Recent records keep their individual counts for the dashboard.
	if len(sum.Recent) != 2 || sum.Recent[0].CacheReadTokens != 500 {
		t.Fatalf("recent records do not keep cache tokens: %+v", sum.Recent)
	}
}

func TestCacheHitRate(t *testing.T) {
	cases := []struct {
		prompt, read int
		want         float64
	}{
		{0, 0, 0},
		{0, 10, 0},
		{100, 0, 0},
		{1000, 250, 25},
		{1000, 1000, 100},
		{100, 200, 100}, // impossible input still cannot report over 100%
	}
	for _, c := range cases {
		if got := CacheHitRate(c.prompt, c.read); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("CacheHitRate(%d, %d) = %v, want %v", c.prompt, c.read, got, c.want)
		}
	}
}

func TestKeySpendSurvivesRename(t *testing.T) {
	dayStart := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

	trk := New("")
	defer trk.Close()
	trk.now = func() time.Time { return at }
	trk.Record(Record{Time: at, Model: "claude/sonnet", APIKey: "old", APIKeyID: "k1", PromptTokens: 1000, TotalTokens: 1000})

	// A rename keeps the ID, so spend is still found under the new name.
	day, month := trk.KeySpend("k1", "new", dayStart, monthStart)
	if math.Abs(day-0.002) > 1e-9 || math.Abs(month-0.002) > 1e-9 {
		t.Fatalf("renamed key spend = %v/%v, want 0.002/0.002", day, month)
	}

	// A legacy record (no ID) still matches a key that kept its name.
	legacy := New("")
	defer legacy.Close()
	legacy.now = func() time.Time { return at }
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
	trk.now = func() time.Time { return at }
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

func TestTokPerSecAggregation(t *testing.T) {
	trk := New(t.TempDir())
	defer trk.Close()
	now := time.Now()
	// 200 tokens in 2000ms + 300 tokens in 3000ms = 500 tokens / 5s = 100 tok/s.
	// The 0-completion error record must not dilute throughput.
	trk.Record(Record{Time: now, Account: "agy/a", Model: "m", APIKey: "k", Project: "p", Status: 200, DurationMs: 2000, PromptTokens: 100, CompletionTokens: 200})
	trk.Record(Record{Time: now, Account: "agy/a", Model: "m", APIKey: "k", Project: "p", Status: 200, DurationMs: 3000, PromptTokens: 100, CompletionTokens: 300})
	trk.Record(Record{Time: now, Account: "agy/a", Model: "m", APIKey: "k", Project: "p", Status: 500, DurationMs: 5000, PromptTokens: 50, CompletionTokens: 0})

	sum := trk.SummaryAt(now)
	if math.Abs(sum.AvgTokPerSec-100) > 1e-6 {
		t.Errorf("Summary.AvgTokPerSec = %v, want 100", sum.AvgTokPerSec)
	}
	if math.Abs(sum.ByAccount[0].AvgTokPerSec-100) > 1e-6 {
		t.Errorf("ByAccount.AvgTokPerSec = %v, want 100", sum.ByAccount[0].AvgTokPerSec)
	}
	if math.Abs(sum.ByModel[0].AvgTokPerSec-100) > 1e-6 {
		t.Errorf("ByModel.AvgTokPerSec = %v, want 100", sum.ByModel[0].AvgTokPerSec)
	}
	if math.Abs(sum.ByKey[0].AvgTokPerSec-100) > 1e-6 {
		t.Errorf("ByKey.AvgTokPerSec = %v, want 100", sum.ByKey[0].AvgTokPerSec)
	}
	if math.Abs(sum.ByProject[0].AvgTokPerSec-100) > 1e-6 {
		t.Errorf("ByProject.AvgTokPerSec = %v, want 100", sum.ByProject[0].AvgTokPerSec)
	}
	if got := FormatTokPerSec(0); got != "-" {
		t.Errorf("FormatTokPerSec(0) = %q, want -", got)
	}
	if got := FormatTokPerSec(42.54); got != "42.5/s" {
		t.Errorf("FormatTokPerSec(42.54) = %q, want 42.5/s", got)
	}
	if got := FormatTokPerSec(142.4); got != "142/s" {
		t.Errorf("FormatTokPerSec(142.4) = %q, want 142/s", got)
	}
}

func TestSwitchedTurnTokenMetrics(t *testing.T) {
	dir := t.TempDir()
	trk := New(dir)
	defer trk.Close()

	now := time.Now()
	// HTTP switch with zero cache reads: a classic cache drop.
	trk.Record(Record{
		Time: now.Add(-3 * time.Minute), Account: "opencode-go/b", Backend: "opencode-go", Model: "deepseek-chat",
		Status: 200, PromptTokens: 9000, CompletionTokens: 100, CacheReadTokens: 0,
		AccountSwitched: true, PrevAccount: "opencode-go/a",
	})
	// ACP/CLI switched turn whose later tool-loop calls still hit cache.
	trk.Record(Record{
		Time: now.Add(-2 * time.Minute), Account: "agy/b", Backend: "agy", Model: "gemini-4-neon",
		Status: 200, PromptTokens: 30000, CompletionTokens: 400, CacheReadTokens: 29000,
		AccountSwitched: true, PrevAccount: "agy/a",
	})
	// Unswitched request never counts toward switched token fields.
	trk.Record(Record{
		Time: now.Add(-1 * time.Minute), Account: "agy/b", Backend: "agy", Model: "gemini-4-neon",
		Status: 200, PromptTokens: 10000, CompletionTokens: 100, CacheReadTokens: 9000,
	})

	reloaded := New(dir)
	defer reloaded.Close()
	sum := reloaded.SummaryAt(now)

	if sum.AccountSwitches != 2 || sum.SwitchCacheDrops != 1 {
		t.Fatalf("switches/drops = %d/%d, want 2/1", sum.AccountSwitches, sum.SwitchCacheDrops)
	}
	if sum.SwitchedPromptTokens != 39000 || sum.SwitchedCacheReadTokens != 29000 || sum.SwitchedUncachedTokens != 10000 {
		t.Errorf("summary switched tokens = %d/%d/%d, want 39000/29000/10000", sum.SwitchedPromptTokens, sum.SwitchedCacheReadTokens, sum.SwitchedUncachedTokens)
	}

	check := func(name string, prompt, read, uncached int) {
		t.Helper()
		if prompt != 30000 || read != 29000 || uncached != 1000 {
			t.Errorf("%s switched tokens = %d/%d/%d, want 30000/29000/1000", name, prompt, read, uncached)
		}
	}
	var acctB *AccountUsage
	for i := range sum.ByAccount {
		if sum.ByAccount[i].Account == "agy/b" {
			acctB = &sum.ByAccount[i]
		}
	}
	if acctB == nil {
		t.Fatal("ByAccount missing agy/b")
	}
	check("account agy/b", acctB.SwitchedPromptTokens, acctB.SwitchedCacheReadTokens, acctB.SwitchedUncachedTokens)
	var model *ModelUsage
	for i := range sum.ByModel {
		if sum.ByModel[i].Model == "gemini-4-neon" {
			model = &sum.ByModel[i]
		}
	}
	if model == nil {
		t.Fatal("ByModel missing gemini-4-neon")
	}
	check("model gemini-4-neon", model.SwitchedPromptTokens, model.SwitchedCacheReadTokens, model.SwitchedUncachedTokens)
}

func TestAccountSwitchCacheDropMetrics(t *testing.T) {
	dir := t.TempDir()
	trk := New(dir)
	defer trk.Close()

	now := time.Now()
	// 1. Unswitched large prompt with 0 cache reads: neither switch nor drop.
	trk.Record(Record{
		Time: now.Add(-4 * time.Minute), Account: "agy/a", Backend: "agy", Model: "claude-sonnet-5-5",
		Status: 200, PromptTokens: 12000, CompletionTokens: 100, CacheReadTokens: 0,
	})
	// 2. Switched below 8000 prompt token threshold: switch only, not a cache drop.
	trk.Record(Record{
		Time: now.Add(-3 * time.Minute), Account: "agy/b", Backend: "agy", Model: "claude-sonnet-5-5",
		Status: 200, PromptTokens: 7999, CompletionTokens: 100, CacheReadTokens: 0,
		AccountSwitched: true, PrevAccount: "agy/a",
	})
	// 3. Switched >= 8000 prompt tokens but with cache hit: switch only, not a cache drop.
	trk.Record(Record{
		Time: now.Add(-2 * time.Minute), Account: "agy/b", Backend: "agy", Model: "claude-sonnet-5-5",
		Status: 200, PromptTokens: 10000, CompletionTokens: 100, CacheReadTokens: 500,
		AccountSwitched: true, PrevAccount: "agy/a",
	})
	// 4. Switched >= 8000 prompt tokens and 0 cache reads: switch AND cache drop.
	trk.Record(Record{
		Time: now.Add(-1 * time.Minute), Account: "agy/b", Backend: "agy", Model: "claude-sonnet-5-5",
		Status: 200, PromptTokens: 8000, CompletionTokens: 200, CacheReadTokens: 0,
		AccountSwitched: true, PrevAccount: "agy/a",
	})

	// Reload from disk to verify JSONL persistence of the new fields.
	reloaded := New(dir)
	defer reloaded.Close()

	sum := reloaded.SummaryAt(now)
	if sum.AccountSwitches != 3 {
		t.Errorf("Summary.AccountSwitches = %d, want 3", sum.AccountSwitches)
	}
	if sum.SwitchCacheDrops != 1 {
		t.Errorf("Summary.SwitchCacheDrops = %d, want 1", sum.SwitchCacheDrops)
	}
	if len(sum.ByModel) != 1 || sum.ByModel[0].AccountSwitches != 3 || sum.ByModel[0].SwitchCacheDrops != 1 {
		t.Errorf("ByModel switch metrics = %+v, want switches=3 drops=1", sum.ByModel)
	}
	var acctB *AccountUsage
	for i := range sum.ByAccount {
		if sum.ByAccount[i].Account == "agy/b" {
			acctB = &sum.ByAccount[i]
		}
	}
	if acctB == nil || acctB.AccountSwitches != 3 || acctB.SwitchCacheDrops != 1 {
		t.Errorf("ByAccount[agy/b] = %+v, want switches=3 drops=1", acctB)
	}
	if len(sum.Recent) == 0 || !sum.Recent[0].AccountSwitched || sum.Recent[0].PrevAccount != "agy/a" {
		t.Errorf("Recent[0] = %+v, want AccountSwitched=true PrevAccount=agy/a", sum.Recent)
	}
}

func TestSummaryRecentNewestFirstAndCappedAt50(t *testing.T) {
	tr := New("")
	base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for i := range 75 {
		tr.Record(Record{
			Time:         base.Add(time.Duration(i) * time.Minute),
			Account:      "openai/a",
			Backend:      "openai",
			Model:        "gpt-4o",
			Status:       200,
			PromptTokens: i + 1,
			TotalTokens:  i + 1,
		})
	}
	sum := tr.SummaryPeriodAt(base.Add(2*time.Hour), "all")
	if len(sum.Recent) != 50 {
		t.Fatalf("Recent len = %d, want 50", len(sum.Recent))
	}
	if sum.Recent[0].PromptTokens != 75 || sum.Recent[49].PromptTokens != 26 {
		t.Fatalf("Recent order mismatch: first=%d last=%d, want 75..26", sum.Recent[0].PromptTokens, sum.Recent[49].PromptTokens)
	}
}

func TestPruneSpendMapsDropsOldEntries(t *testing.T) {
	tr := New("")
	day1 := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	day60 := day1.AddDate(0, 0, 60)
	month15 := day1.AddDate(0, 15, 0)
	now := day1
	tr.now = func() time.Time { return now }

	rec := func(ts time.Time) Record {
		return Record{
			Time:             ts,
			APIKeyID:         "k1",
			Model:            "gpt-4o",
			PromptTokens:     1000,
			CompletionTokens: 1000,
			TotalTokens:      2000,
			Status:           200,
		}
	}

	tr.Record(rec(day1))
	if _, ok := tr.keyDay[spendBucket("k1", day1.Format("2006-01-02"))]; !ok {
		t.Fatalf("expected day1 entry to remain until it is older than the retention window")
	}
	now = day60
	tr.Record(rec(day60))
	if _, ok := tr.keyDay[spendBucket("k1", day1.Format("2006-01-02"))]; ok {
		t.Fatalf("expected day1 entry to be pruned after day60")
	}
	if _, ok := tr.keyMonth[spendBucket("k1", day1.Format("2006-01"))]; !ok {
		t.Fatalf("expected day1 month entry to remain after only 60 days")
	}

	now = month15
	tr.Record(rec(month15))
	if _, ok := tr.keyMonth[spendBucket("k1", day1.Format("2006-01"))]; ok {
		t.Fatalf("expected day1 month entry to be pruned after 15 months")
	}
	if _, ok := tr.keyDay[spendBucket("k1", month15.Format("2006-01-02"))]; !ok {
		t.Fatalf("expected latest day entry to remain")
	}
	if _, ok := tr.keyMonth[spendBucket("k1", month15.Format("2006-01"))]; !ok {
		t.Fatalf("expected latest month entry to remain")
	}
}

func TestSpendPruningUsesServerClockNotFutureRecord(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	rec := func(ts time.Time) Record {
		return Record{
			Time:             ts,
			APIKeyID:         "k1",
			Model:            "gpt-4o",
			PromptTokens:     1000,
			CompletionTokens: 1000,
			TotalTokens:      2000,
			Status:           200,
		}
	}
	current := rec(now)
	future := rec(now.AddDate(1, 0, 0))
	wantCurrent, ok := current.cost()
	if !ok {
		t.Fatal("current record has no price")
	}

	for _, order := range []string{"current-first", "future-first"} {
		t.Run(order, func(t *testing.T) {
			tr := New("")
			defer tr.Close()
			tr.now = func() time.Time { return now }
			if order == "current-first" {
				tr.Record(current)
				tr.Record(future)
			} else {
				tr.Record(future)
				tr.Record(current)
			}
			day, month := tr.KeySpend("k1", "k1", dayStart, monthStart)
			if math.Abs(day-wantCurrent) > 1e-9 || math.Abs(month-wantCurrent) > 1e-9 {
				t.Fatalf("current spend = %v day / %v month, want %v", day, month, wantCurrent)
			}
			if _, ok := tr.keyDay[spendBucket("k1", now.Format("2006-01-02"))]; !ok {
				t.Fatal("current day bucket was erased by the future-dated record")
			}
			if _, ok := tr.keyMonth[spendBucket("k1", now.Format("2006-01"))]; !ok {
				t.Fatal("current month bucket was erased by the future-dated record")
			}
		})
	}
}

func TestSpendMapsHandleOutOfOrderRecords(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	rec := func(ts time.Time) Record {
		return Record{
			Time:             ts,
			APIKeyID:         "k1",
			Model:            "gpt-4o",
			PromptTokens:     1000,
			CompletionTokens: 1000,
			TotalTokens:      2000,
			Status:           200,
		}
	}
	recent := rec(now)
	withinWindow := rec(now.AddDate(0, 0, -4))
	expired := rec(now.AddDate(0, 0, -50))
	wantDay, _ := recent.cost()
	wantMonth := wantDay
	if cost, ok := withinWindow.cost(); ok {
		wantMonth += cost
	}

	tr := New("")
	defer tr.Close()
	tr.now = func() time.Time { return now }
	tr.Record(recent)
	tr.Record(withinWindow)
	tr.Record(expired)

	day, month := tr.KeySpend("k1", "k1", dayStart, monthStart)
	if math.Abs(day-wantDay) > 1e-9 {
		t.Fatalf("day spend = %v, want %v", day, wantDay)
	}
	if math.Abs(month-wantMonth) > 1e-9 {
		t.Fatalf("month spend = %v, want %v", month, wantMonth)
	}
	if _, ok := tr.keyDay[spendBucket("k1", withinWindow.Time.Format("2006-01-02"))]; !ok {
		t.Fatal("older record within retention was dropped when it arrived after a newer one")
	}
	if _, ok := tr.keyDay[spendBucket("k1", expired.Time.Format("2006-01-02"))]; ok {
		t.Fatal("expired out-of-order record was kept")
	}
}

func TestTrackerReloadsReplacedFileOfEqualSize(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	tr := New(dir)
	tr.now = func() time.Time { return at }
	tr.Record(Record{Time: at, Account: "a", Model: "m", APIKey: "old", APIKeyID: "k1", Status: 200, PromptTokens: 10, TotalTokens: 10})
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "usage.jsonl")
	oldBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Record{Time: at, Account: "b", Model: "m", APIKey: "new", APIKeyID: "k2", Status: 200, PromptTokens: 10, TotalTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	newBytes := append(raw, '\n')
	if len(newBytes) != len(oldBytes) {
		t.Fatalf("replacement size = %d, want %d", len(newBytes), len(oldBytes))
	}
	tmp := filepath.Join(dir, "usage.jsonl.tmp")
	if err := os.WriteFile(tmp, newBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}

	tr.Refresh()
	sum := tr.SummaryAt(at)
	if sum.TotalRequests != 1 {
		t.Fatalf("total requests = %d, want 1", sum.TotalRequests)
	}
	if len(sum.Recent) != 1 || sum.Recent[0].Account != "b" {
		t.Fatalf("recent = %+v, want replacement record with account b", sum.Recent)
	}
}

func TestSummaryLiveTokPerSecConcurrentSum(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	tr := NewWithClock(t.TempDir(), func() time.Time { return now })
	defer tr.Close()

	// 10 concurrent agents each generating 100 tok/s over the last 10s -> 1000 tok/s global sum.
	for i := range 10 {
		tr.Record(Record{
			Time:             now,
			Account:          "acct/" + string(rune('a'+i)),
			Model:            "deepseek-v4.1-flash-1214",
			Status:           200,
			DurationMs:       10_000,
			PromptTokens:     100,
			CompletionTokens: 1000,
		})
	}
	// A stale request before the 10s window must not contribute to live TPS.
	tr.Record(Record{
		Time:             now.Add(-20 * time.Second),
		Account:          "acct/old",
		Model:            "deepseek-v4.1-flash-1214",
		Status:           200,
		DurationMs:       5_000,
		PromptTokens:     100,
		CompletionTokens: 5000,
	})

	sum := tr.SummaryPeriodAt(now, "1h")
	if sum.LiveWindowSec != 10 {
		t.Fatalf("LiveWindowSec = %d, want 10", sum.LiveWindowSec)
	}
	if sum.LiveRequests != 10 {
		t.Fatalf("LiveRequests = %d, want 10", sum.LiveRequests)
	}
	if math.Abs(sum.LiveTokPerSec-1000) > 1e-6 {
		t.Fatalf("LiveTokPerSec = %v, want 1000", sum.LiveTokPerSec)
	}
	// After 11s with no new requests, live TPS decays to zero.
	later := tr.SummaryPeriodAt(now.Add(11*time.Second), "1h")
	if later.LiveTokPerSec != 0 || later.LiveRequests != 0 {
		t.Fatalf("decayed LiveTokPerSec/LiveRequests = %v/%d, want 0/0", later.LiveTokPerSec, later.LiveRequests)
	}
}
