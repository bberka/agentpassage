package usage

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Record struct {
	Time             time.Time `json:"time"`
	Account          string    `json:"account"`
	Backend          string    `json:"backend"`
	Model            string    `json:"model"`
	Endpoint         string    `json:"endpoint"`
	APIKey           string    `json:"api_key,omitempty"`
	APIKeyID         string    `json:"api_key_id,omitempty"`
	Project          string    `json:"project,omitempty"`
	Status           int       `json:"status"`
	DurationMs       int64     `json:"duration_ms"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	CacheReadTokens  int       `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int       `json:"cache_write_tokens,omitempty"`
	EstimatedCostUSD float64   `json:"estimated_cost_usd,omitempty"`
	Estimated        bool      `json:"estimated,omitempty"`
	AccountSwitched  bool      `json:"account_switched,omitempty"`
	PrevAccount      string    `json:"prev_account,omitempty"`
}

// SwitchCacheDropMinPromptTokens is the minimum prompt token count on a
// switched request with zero cache-read tokens to count as a switch-induced
// prompt-cache drop.
const SwitchCacheDropMinPromptTokens = 8000

// IsSwitchCacheDrop reports whether this record represents a likely
// account-switch-induced prompt-cache drop.
func (r Record) IsSwitchCacheDrop() bool {
	return r.AccountSwitched && r.PromptTokens >= SwitchCacheDropMinPromptTokens && r.CacheReadTokens == 0
}

type Bucket struct {
	Label            string  `json:"label"`
	Requests         int     `json:"requests"`
	Errors           int     `json:"errors"`
	Tokens           int     `json:"tokens"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
}

type AccountUsage struct {
	Account          string  `json:"account"`
	Backend          string  `json:"backend"`
	Requests         int     `json:"requests"`
	Errors           int     `json:"errors"`
	Reqs1h           int     `json:"reqs_1h"`
	Reqs5h           int     `json:"reqs_5h"`
	Reqs24h          int     `json:"reqs_24h"`
	Reqs7d           int     `json:"reqs_7d"`
	Tokens5h         int     `json:"tokens_5h"`
	Tokens7d         int     `json:"tokens_7d"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	AccountSwitches  int     `json:"account_switches,omitempty"`
	SwitchCacheDrops int     `json:"switch_cache_drops,omitempty"`
	// Switched* count prompt tokens on switched turns, including turns whose
	// later tool-loop calls still hit cache (ACP/CLI), which IsSwitchCacheDrop
	// cannot see.
	SwitchedPromptTokens    int       `json:"switched_prompt_tokens,omitempty"`
	SwitchedCacheReadTokens int       `json:"switched_cache_read_tokens,omitempty"`
	SwitchedUncachedTokens  int       `json:"switched_uncached_tokens,omitempty"`
	TotalTokens             int       `json:"total_tokens"`
	EstimatedCostUSD        float64   `json:"estimated_cost_usd,omitempty"`
	AvgLatencyMs            int64     `json:"avg_latency_ms"`
	AvgTokPerSec            float64   `json:"avg_tok_per_sec"`
	LastUsed                time.Time `json:"last_used"`
}

type ModelUsage struct {
	Model                   string  `json:"model"`
	Requests                int     `json:"requests"`
	Errors                  int     `json:"errors"`
	PromptTokens            int     `json:"prompt_tokens"`
	CompletionTokens        int     `json:"completion_tokens"`
	CacheReadTokens         int     `json:"cache_read_tokens"`
	CacheWriteTokens        int     `json:"cache_write_tokens"`
	CacheHitRate            float64 `json:"cache_hit_rate"`
	AccountSwitches         int     `json:"account_switches,omitempty"`
	SwitchCacheDrops        int     `json:"switch_cache_drops,omitempty"`
	SwitchedPromptTokens    int     `json:"switched_prompt_tokens,omitempty"`
	SwitchedCacheReadTokens int     `json:"switched_cache_read_tokens,omitempty"`
	SwitchedUncachedTokens  int     `json:"switched_uncached_tokens,omitempty"`
	TotalTokens             int     `json:"total_tokens"`
	EstimatedCostUSD        float64 `json:"estimated_cost_usd,omitempty"`
	AvgLatencyMs            int64   `json:"avg_latency_ms"`
	AvgTokPerSec            float64 `json:"avg_tok_per_sec"`
}

type KeyUsage struct {
	Key              string  `json:"key"`
	Requests         int     `json:"requests"`
	Errors           int     `json:"errors"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	TotalTokens      int     `json:"total_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd,omitempty"`
	AvgLatencyMs     int64   `json:"avg_latency_ms"`
	AvgTokPerSec     float64 `json:"avg_tok_per_sec"`
}

type ProjectUsage struct {
	Project          string  `json:"project"`
	Requests         int     `json:"requests"`
	Errors           int     `json:"errors"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	TotalTokens      int     `json:"total_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd,omitempty"`
	AvgLatencyMs     int64   `json:"avg_latency_ms"`
	AvgTokPerSec     float64 `json:"avg_tok_per_sec"`
}

type Summary struct {
	GeneratedAt             time.Time `json:"generated_at"`
	Period                  string    `json:"period"`
	TotalRequests           int       `json:"total_requests"`
	SuccessRequests         int       `json:"success_requests"`
	ErrorRequests           int       `json:"error_requests"`
	SuccessRate             float64   `json:"success_rate"`
	Requests24h             int       `json:"requests_24h"`
	Requests7d              int       `json:"requests_7d"`
	PromptTokens            int       `json:"prompt_tokens"`
	CompletionTokens        int       `json:"completion_tokens"`
	CacheReadTokens         int       `json:"cache_read_tokens"`
	CacheWriteTokens        int       `json:"cache_write_tokens"`
	CacheHitRate            float64   `json:"cache_hit_rate"`
	AccountSwitches         int       `json:"account_switches,omitempty"`
	SwitchCacheDrops        int       `json:"switch_cache_drops,omitempty"`
	SwitchedPromptTokens    int       `json:"switched_prompt_tokens,omitempty"`
	SwitchedCacheReadTokens int       `json:"switched_cache_read_tokens,omitempty"`
	SwitchedUncachedTokens  int       `json:"switched_uncached_tokens,omitempty"`
	TotalTokens             int       `json:"total_tokens"`
	Tokens24h               int       `json:"tokens_24h"`
	EstimatedCostUSD        float64   `json:"estimated_cost_usd"`
	CostEstimated           bool      `json:"cost_estimated"`
	// UnpricedRequests used tokens on a model with no listed price, so
	// EstimatedCostUSD leaves them out.
	UnpricedRequests int            `json:"unpriced_requests,omitempty"`
	AvgLatencyMs     int64          `json:"avg_latency_ms"`
	AvgTokPerSec     float64        `json:"avg_tok_per_sec"`
	LiveTokPerSec    float64        `json:"live_tok_per_sec"`
	LiveWindowSec    int            `json:"live_window_sec"`
	LiveRequests     int            `json:"live_requests,omitempty"`
	Hourly24h        []Bucket       `json:"hourly_24h"`
	Daily14d         []Bucket       `json:"daily_14d"`
	ByAccount        []AccountUsage `json:"by_account"`
	ByModel          []ModelUsage   `json:"by_model"`
	ByKey            []KeyUsage     `json:"by_key,omitempty"`
	ByProject        []ProjectUsage `json:"by_project,omitempty"`
	Recent           []Record       `json:"recent"`
}

const (
	maxInMemoryRecords = 20000
	hotRefreshInterval = time.Second
)

type cachedSummary struct {
	version uint64
	at      time.Time
	sum     Summary
}

// Tracker records per-request usage metrics in memory and persists them to <dataDir>/usage.jsonl.
type Tracker struct {
	mu       sync.RWMutex
	file     *os.File
	path     string
	records  []Record
	version  uint64
	cache    map[string]cachedSummary
	offset   int64 // bytes of the usage file already loaded
	lastInfo os.FileInfo
	lastSync time.Time
	now      func() time.Time
	// keyDay and keyMonth keep per-key spend per calendar day and month. They
	// are separate from records so the in-memory ring buffer (maxInMemoryRecords)
	// cannot drop older spend and undercount a busy month.
	keyDay       map[string]float64 // "keyID\x00YYYY-MM-DD" -> USD
	keyMonth     map[string]float64 // "keyID\x00YYYY-MM"   -> USD
	lastPruneDay string             // latest "YYYY-MM-DD" seen for pruning
}

func New(dataDir string) *Tracker {
	return NewWithClock(dataDir, time.Now)
}

// NewWithClock creates a Tracker whose retention pruning uses now as the
// trusted clock. A nil clock falls back to time.Now.
func NewWithClock(dataDir string, now func() time.Time) *Tracker {
	if now == nil {
		now = time.Now
	}
	t := &Tracker{
		records: make([]Record, 0, 256),
		cache:   make(map[string]cachedSummary),
		now:     now,
	}
	if dataDir != "" {
		t.path = filepath.Join(dataDir, "usage.jsonl")
		t.syncLocked()
		if err := os.MkdirAll(dataDir, 0o700); err == nil {
			if f, err := os.OpenFile(t.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				t.file = f
			}
		}
	}
	return t
}

func (t *Tracker) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		err := t.file.Close()
		t.file = nil
		return err
	}
	return nil
}

func (t *Tracker) nowTime() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// syncLocked loads records appended to the usage file since the last read,
// including those written by other apx processes (`apx acp`). A line still
// being written is left for the next call.
func (t *Tracker) syncLocked() {
	if t.path == "" {
		return
	}
	t.lastSync = time.Now()
	info, err := os.Stat(t.path)
	if err != nil {
		return
	}
	if t.lastInfo != nil && os.SameFile(t.lastInfo, info) && info.Size() == t.offset {
		return
	}
	f, err := os.Open(t.path)
	if err != nil {
		return
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return
	}
	if t.lastInfo == nil || !os.SameFile(t.lastInfo, opened) || opened.Size() < t.offset {
		t.offset, t.records = 0, t.records[:0] // truncated or replaced
		t.keyDay, t.keyMonth, t.lastPruneDay = nil, nil, ""
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break
		}
		t.offset += int64(len(line))
		var rec Record
		if json.Unmarshal(line, &rec) == nil && !rec.Time.IsZero() {
			t.addRecordLocked(rec)
		}
	}
	t.lastInfo = opened
	t.trimLocked()
}

func (t *Tracker) trimLocked() {
	if len(t.records) > maxInMemoryRecords {
		t.records = t.records[len(t.records)-maxInMemoryRecords:]
	}
}

// spendKeyID is the key a record is charged to: the stable key ID when known,
// else the key name (legacy records written before IDs were recorded).
func spendKeyID(rec Record) string {
	if rec.APIKeyID != "" {
		return rec.APIKeyID
	}
	return rec.APIKey
}

// spendBucket joins a key and a calendar period ("2006-01" or "2006-01-02")
// into one map key. The \x00 separator cannot appear in a key ID or a period.
func spendBucket(key, period string) string {
	return key + "\x00" + period
}

const (
	spendDayRetentionDays     = 40
	spendMonthRetentionMonths = 13
	maxRecentRecords          = 50
)

// addRecordLocked appends a record and folds its cost into the per-key day and
// month aggregates, which the ring-buffer trim never touches.
func (t *Tracker) addRecordLocked(rec Record) {
	t.records = append(t.records, rec)
	t.version++
	key := spendKeyID(rec)
	if key == "" {
		return
	}
	usd, ok := rec.cost()
	if !ok {
		return
	}
	loc := rec.Time.Location()
	dayTime := time.Date(rec.Time.Year(), rec.Time.Month(), rec.Time.Day(), 0, 0, 0, 0, loc)
	day := dayTime.Format("2006-01-02")
	month := time.Date(rec.Time.Year(), rec.Time.Month(), 1, 0, 0, 0, 0, loc).Format("2006-01")
	if t.keyDay == nil {
		t.keyDay = make(map[string]float64)
	}
	if t.keyMonth == nil {
		t.keyMonth = make(map[string]float64)
	}
	now := t.nowTime()
	dayCutoff := now.AddDate(0, 0, -spendDayRetentionDays).Format("2006-01-02")
	monthCutoff := now.AddDate(0, -spendMonthRetentionMonths, 0).Format("2006-01")
	if day >= dayCutoff {
		t.keyDay[spendBucket(key, day)] += usd
	}
	if month >= monthCutoff {
		t.keyMonth[spendBucket(key, month)] += usd
	}
	if nowDay := now.Format("2006-01-02"); nowDay > t.lastPruneDay {
		t.lastPruneDay = nowDay
		t.pruneSpendMapsLocked(now)
	}
}

func (t *Tracker) pruneSpendMapsLocked(ref time.Time) {
	dayCutoff := ref.AddDate(0, 0, -spendDayRetentionDays).Format("2006-01-02")
	for k := range t.keyDay {
		if idx := strings.LastIndexByte(k, 0); idx >= 0 && k[idx+1:] < dayCutoff {
			delete(t.keyDay, k)
		}
	}
	monthCutoff := ref.AddDate(0, -spendMonthRetentionMonths, 0).Format("2006-01")
	for k := range t.keyMonth {
		if idx := strings.LastIndexByte(k, 0); idx >= 0 && k[idx+1:] < monthCutoff {
			delete(t.keyMonth, k)
		}
	}
}

// Refresh picks up records other processes have written.
func (t *Tracker) Refresh() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.syncLocked()
}

// refreshIfStale avoids hammering os.Stat on hot routing paths while still
// picking up cross-process writes within maxAge.
func (t *Tracker) refreshIfStale(maxAge time.Duration) {
	t.mu.RLock()
	fresh := !t.lastSync.IsZero() && time.Since(t.lastSync) < maxAge
	t.mu.RUnlock()
	if fresh {
		return
	}
	t.Refresh()
}

func (t *Tracker) Record(rec Record) {
	if rec.Time.IsZero() {
		rec.Time = time.Now()
	}
	if rec.TotalTokens == 0 && (rec.PromptTokens > 0 || rec.CompletionTokens > 0) {
		rec.TotalTokens = rec.PromptTokens + rec.CompletionTokens
	}
	if usd, ok := rec.cost(); ok {
		rec.EstimatedCostUSD = usd
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		if raw, err := json.Marshal(rec); err == nil {
			line := append(raw, '\n')
			if n, err := t.file.Write(line); err == nil {
				if info, serr := t.file.Stat(); serr == nil && info.Size() == t.offset+int64(n) {
					t.offset += int64(n)
					t.lastInfo = info
					t.addRecordLocked(rec)
					t.trimLocked()
					return
				}
				t.syncLocked()
				return
			}
		}
	}
	t.addRecordLocked(rec)
	t.trimLocked()
}

// KeySpend returns what an API key has spent since dayStart and since
// monthStart, priced the way summaries price it. Spend is matched by the
// key's stable ID so a rename keeps it; legacy records without an ID still
// match by the key's current name.
func (t *Tracker) KeySpend(keyID, keyName string, dayStart, monthStart time.Time) (day, month float64) {
	t.refreshIfStale(hotRefreshInterval)
	t.mu.RLock()
	defer t.mu.RUnlock()
	day = t.keyDay[spendBucket(keyID, dayStart.Format("2006-01-02"))]
	month = t.keyMonth[spendBucket(keyID, monthStart.Format("2006-01"))]
	if keyName != "" && keyName != keyID {
		day += t.keyDay[spendBucket(keyName, dayStart.Format("2006-01-02"))]
		month += t.keyMonth[spendBucket(keyName, monthStart.Format("2006-01"))]
	}
	return day, month
}

// cost prices a record from its token counts with the current price table.
// Image and audio requests carry no tokens, so they fall back to a flat
// per-request reference price.
func (r Record) cost() (float64, bool) {
	if r.TotalTokens > 0 {
		return EstimateCostUSD(r.Model, Tokens{
			Prompt:     r.PromptTokens,
			CacheRead:  r.CacheReadTokens,
			CacheWrite: r.CacheWriteTokens,
			Completion: r.CompletionTokens,
		}, r.Time)
	}
	return requestPrice(r.Model)
}

// addToBucket folds a request into a time-series bucket.
func addToBucket(b *Bucket, r Record, isErr bool) {
	b.Requests++
	b.Tokens += r.TotalTokens
	b.PromptTokens += r.PromptTokens
	b.CompletionTokens += r.CompletionTokens
	b.CacheReadTokens += r.CacheReadTokens
	b.CacheWriteTokens += r.CacheWriteTokens
	if isErr {
		b.Errors++
	}
}

// CacheHitRate is the share of prompt (input) tokens served from the prompt
// cache: CacheReadTokens / PromptTokens as a percentage. It is 0 when no
// prompt tokens were recorded, and never above 100.
func CacheHitRate(promptTokens, cacheReadTokens int) float64 {
	if promptTokens <= 0 || cacheReadTokens <= 0 {
		return 0
	}
	rate := float64(cacheReadTokens) * 100 / float64(promptTokens)
	return min(rate, 100)
}

// uncachedPromptTokens is the prompt input not served from cache.
func uncachedPromptTokens(r Record) int {
	if r.CacheReadTokens >= r.PromptTokens {
		return 0
	}
	return r.PromptTokens - r.CacheReadTokens
}

// TokPerSec returns effective output throughput (completion tokens per second)
// over total request duration. Returns 0 when either input is non-positive.
func TokPerSec(completionTokens int, durationMs int64) float64 {
	if completionTokens <= 0 || durationMs <= 0 {
		return 0
	}
	return float64(completionTokens) * 1000 / float64(durationMs)
}

// EstimateTokens provides a lightweight ~4 chars/token estimate when streaming ACP/CLI backends omit usage counts.
func EstimateTokens(text string) int {
	n := len(text)
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

func (t *Tracker) Summary() Summary {
	return t.SummaryPeriodAt(time.Now(), "all")
}

func (t *Tracker) SummaryAt(now time.Time) Summary {
	return t.SummaryPeriodAt(now, "all")
}

func (t *Tracker) SummaryPeriod(period string) Summary {
	t.refreshIfStale(hotRefreshInterval)
	now := time.Now()
	normPeriod, _ := periodCutoff(now, period)
	t.mu.RLock()
	if c, ok := t.cache[normPeriod]; ok && c.version == t.version && now.Sub(c.at) < 15*time.Second {
		sum := c.sum
		t.mu.RUnlock()
		return sum
	}
	ver := t.version
	t.mu.RUnlock()

	sum := t.summaryPeriodAt(now, normPeriod)
	t.mu.Lock()
	if t.version == ver {
		if t.cache == nil {
			t.cache = make(map[string]cachedSummary)
		}
		t.cache[normPeriod] = cachedSummary{version: ver, at: now, sum: sum}
	}
	t.mu.Unlock()
	return sum
}

func periodCutoff(now time.Time, period string) (string, time.Time) {
	switch period {
	case "1h":
		return "1h", now.Add(-1 * time.Hour)
	case "24h", "1d":
		return "24h", now.Add(-24 * time.Hour)
	case "7d":
		return "7d", now.Add(-7 * 24 * time.Hour)
	case "30d":
		return "30d", now.Add(-30 * 24 * time.Hour)
	default:
		return "all", time.Time{}
	}
}

func (t *Tracker) SummaryPeriodAt(now time.Time, period string) Summary {
	t.Refresh()
	return t.summaryPeriodAt(now, period)
}

func (t *Tracker) summaryPeriodAt(now time.Time, period string) Summary {
	t.mu.RLock()
	recs := append([]Record(nil), t.records...)
	t.mu.RUnlock()

	normPeriod, cutoffPeriod := periodCutoff(now, period)
	s := Summary{
		GeneratedAt:   now,
		Period:        normPeriod,
		CostEstimated: true,
		Hourly24h:     make([]Bucket, 24),
		Daily14d:      make([]Bucket, 14),
	}

	hourStart := now.Truncate(time.Hour).Add(-23 * time.Hour)
	for i := range 24 {
		s.Hourly24h[i].Label = hourStart.Add(time.Duration(i) * time.Hour).Format("15:00")
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	dayStart := today.AddDate(0, 0, -13)
	for i := range 14 {
		s.Daily14d[i].Label = dayStart.AddDate(0, 0, i).Format("01-02")
	}

	cutoff1h := now.Add(-1 * time.Hour)
	cutoff5h := now.Add(-5 * time.Hour)
	cutoff24h := now.Add(-24 * time.Hour)
	cutoff7d := now.Add(-7 * 24 * time.Hour)
	const liveWindowSec = 10
	liveStart := now.Add(-liveWindowSec * time.Second)
	var liveTokens float64
	var liveReqs int

	type acctAgg struct {
		u        AccountUsage
		latSumMs int64
		tokOut   int
		tokDurMs int64
	}
	type modelAgg struct {
		u        ModelUsage
		latSumMs int64
		tokOut   int
		tokDurMs int64
	}
	type keyAgg struct {
		u        KeyUsage
		latSumMs int64
		tokOut   int
		tokDurMs int64
	}
	type projAgg struct {
		u        ProjectUsage
		latSumMs int64
		tokOut   int
		tokDurMs int64
	}
	acctMap := make(map[string]*acctAgg)
	modelMap := make(map[string]*modelAgg)
	keyMap := make(map[string]*keyAgg)
	projMap := make(map[string]*projAgg)
	var totalLatMs int64
	var totalTokOut int
	var totalTokDurMs int64
	var recentRing [maxRecentRecords]Record
	var recentTotal int

	for _, r := range recs {
		// Always compute rolling 1h/5h/24h/7d windows per account for quota/budget tracking.
		acctKey := r.Account
		if acctKey == "" {
			acctKey = "(unrouted)"
		}
		aa, ok := acctMap[acctKey]
		if !ok {
			aa = &acctAgg{u: AccountUsage{Account: acctKey, Backend: r.Backend}}
			acctMap[acctKey] = aa
		}
		if !r.Time.Before(cutoff1h) {
			aa.u.Reqs1h++
		}
		if !r.Time.Before(cutoff5h) {
			aa.u.Reqs5h++
			aa.u.Tokens5h += r.TotalTokens
		}
		if !r.Time.Before(cutoff24h) {
			aa.u.Reqs24h++
			s.Requests24h++
			s.Tokens24h += r.TotalTokens
		}
		if !r.Time.Before(cutoff7d) {
			aa.u.Reqs7d++
			aa.u.Tokens7d += r.TotalTokens
			s.Requests7d++
		}

		if r.CompletionTokens > 0 && r.DurationMs > 0 && !r.Time.Before(liveStart) && !r.Time.After(now) {
			rStart := r.Time.Add(-time.Duration(r.DurationMs) * time.Millisecond)
			ovStart := rStart
			if ovStart.Before(liveStart) {
				ovStart = liveStart
			}
			if r.Time.After(ovStart) {
				overlapMs := float64(r.Time.Sub(ovStart)) / float64(time.Millisecond)
				liveTokens += float64(r.CompletionTokens) * (overlapMs / float64(r.DurationMs))
				liveReqs++
			}
		}

		if !cutoffPeriod.IsZero() && r.Time.Before(cutoffPeriod) {
			continue
		}
		recentRing[recentTotal%maxRecentRecords] = r
		recentTotal++

		// Stored costs are ignored so that old records follow price fixes.
		cost, priced := r.cost()
		if !priced && r.TotalTokens > 0 {
			s.UnpricedRequests++
		}

		s.TotalRequests++
		isErr := r.Status >= 400 || r.Status == 0
		if isErr {
			s.ErrorRequests++
		} else {
			s.SuccessRequests++
		}
		s.PromptTokens += r.PromptTokens
		s.CompletionTokens += r.CompletionTokens
		s.CacheReadTokens += r.CacheReadTokens
		s.CacheWriteTokens += r.CacheWriteTokens
		switchCacheDrop := r.IsSwitchCacheDrop()
		if r.AccountSwitched {
			s.AccountSwitches++
			if switchCacheDrop {
				s.SwitchCacheDrops++
			}
			s.SwitchedPromptTokens += r.PromptTokens
			s.SwitchedCacheReadTokens += r.CacheReadTokens
			s.SwitchedUncachedTokens += uncachedPromptTokens(r)
		}
		s.TotalTokens += r.TotalTokens
		s.EstimatedCostUSD += cost
		totalLatMs += r.DurationMs
		hasTokDur := r.CompletionTokens > 0 && r.DurationMs > 0
		if hasTokDur {
			totalTokOut += r.CompletionTokens
			totalTokDurMs += r.DurationMs
		}

		if !r.Time.Before(hourStart) {
			idx := int(r.Time.Truncate(time.Hour).Sub(hourStart) / time.Hour)
			if idx >= 0 && idx < 24 {
				addToBucket(&s.Hourly24h[idx], r, isErr)
			}
		}

		rDay := time.Date(r.Time.Year(), r.Time.Month(), r.Time.Day(), 0, 0, 0, 0, now.Location())
		if !rDay.Before(dayStart) {
			idx := int(rDay.Sub(dayStart) / (24 * time.Hour))
			if idx >= 0 && idx < 14 {
				addToBucket(&s.Daily14d[idx], r, isErr)
			}
		}

		// Per-account (period-filtered)
		aa.u.Requests++
		if isErr {
			aa.u.Errors++
		}
		aa.u.PromptTokens += r.PromptTokens
		aa.u.CompletionTokens += r.CompletionTokens
		aa.u.CacheReadTokens += r.CacheReadTokens
		aa.u.CacheWriteTokens += r.CacheWriteTokens
		if r.AccountSwitched {
			aa.u.AccountSwitches++
			if switchCacheDrop {
				aa.u.SwitchCacheDrops++
			}
			aa.u.SwitchedPromptTokens += r.PromptTokens
			aa.u.SwitchedCacheReadTokens += r.CacheReadTokens
			aa.u.SwitchedUncachedTokens += uncachedPromptTokens(r)
		}
		aa.u.TotalTokens += r.TotalTokens
		aa.u.EstimatedCostUSD += cost
		aa.latSumMs += r.DurationMs
		if hasTokDur {
			aa.tokOut += r.CompletionTokens
			aa.tokDurMs += r.DurationMs
		}
		if r.Time.After(aa.u.LastUsed) {
			aa.u.LastUsed = r.Time
		}

		mKey := r.Model
		if mKey == "" {
			mKey = "(unknown)"
		}
		ma, ok := modelMap[mKey]
		if !ok {
			ma = &modelAgg{u: ModelUsage{Model: mKey}}
			modelMap[mKey] = ma
		}
		ma.u.Requests++
		if isErr {
			ma.u.Errors++
		}
		ma.u.PromptTokens += r.PromptTokens
		ma.u.CompletionTokens += r.CompletionTokens
		ma.u.CacheReadTokens += r.CacheReadTokens
		ma.u.CacheWriteTokens += r.CacheWriteTokens
		if r.AccountSwitched {
			ma.u.AccountSwitches++
			if switchCacheDrop {
				ma.u.SwitchCacheDrops++
			}
			ma.u.SwitchedPromptTokens += r.PromptTokens
			ma.u.SwitchedCacheReadTokens += r.CacheReadTokens
			ma.u.SwitchedUncachedTokens += uncachedPromptTokens(r)
		}
		ma.u.TotalTokens += r.TotalTokens
		ma.u.EstimatedCostUSD += cost
		ma.latSumMs += r.DurationMs
		if hasTokDur {
			ma.tokOut += r.CompletionTokens
			ma.tokDurMs += r.DurationMs
		}

		kName := r.APIKey
		if kName == "" {
			kName = "local-admin"
		}
		ka, ok := keyMap[kName]
		if !ok {
			ka = &keyAgg{u: KeyUsage{Key: kName}}
			keyMap[kName] = ka
		}
		ka.u.Requests++
		if isErr {
			ka.u.Errors++
		}
		ka.u.PromptTokens += r.PromptTokens
		ka.u.CompletionTokens += r.CompletionTokens
		ka.u.CacheReadTokens += r.CacheReadTokens
		ka.u.CacheWriteTokens += r.CacheWriteTokens
		ka.u.TotalTokens += r.TotalTokens
		ka.u.EstimatedCostUSD += cost
		ka.latSumMs += r.DurationMs
		if hasTokDur {
			ka.tokOut += r.CompletionTokens
			ka.tokDurMs += r.DurationMs
		}

		pName := r.Project
		if pName == "" {
			pName = "(default)"
		}
		pa, ok := projMap[pName]
		if !ok {
			pa = &projAgg{u: ProjectUsage{Project: pName}}
			projMap[pName] = pa
		}
		pa.u.Requests++
		if isErr {
			pa.u.Errors++
		}
		pa.u.PromptTokens += r.PromptTokens
		pa.u.CompletionTokens += r.CompletionTokens
		pa.u.CacheReadTokens += r.CacheReadTokens
		pa.u.CacheWriteTokens += r.CacheWriteTokens
		pa.u.TotalTokens += r.TotalTokens
		pa.u.EstimatedCostUSD += cost
		pa.latSumMs += r.DurationMs
		if hasTokDur {
			pa.tokOut += r.CompletionTokens
			pa.tokDurMs += r.DurationMs
		}
	}

	if s.TotalRequests > 0 {
		s.SuccessRate = float64(s.SuccessRequests) * 100.0 / float64(s.TotalRequests)
		s.AvgLatencyMs = totalLatMs / int64(s.TotalRequests)
	}
	s.AvgTokPerSec = TokPerSec(totalTokOut, totalTokDurMs)
	s.LiveWindowSec = liveWindowSec
	s.LiveTokPerSec = liveTokens / float64(liveWindowSec)
	s.LiveRequests = liveReqs
	s.CacheHitRate = CacheHitRate(s.PromptTokens, s.CacheReadTokens)
	for i := range s.Hourly24h {
		s.Hourly24h[i].CacheHitRate = CacheHitRate(s.Hourly24h[i].PromptTokens, s.Hourly24h[i].CacheReadTokens)
	}
	for i := range s.Daily14d {
		s.Daily14d[i].CacheHitRate = CacheHitRate(s.Daily14d[i].PromptTokens, s.Daily14d[i].CacheReadTokens)
	}

	for _, aa := range acctMap {
		if aa.u.Requests == 0 && aa.u.Reqs7d == 0 {
			continue
		}
		if aa.u.Requests > 0 {
			aa.u.AvgLatencyMs = aa.latSumMs / int64(aa.u.Requests)
		}
		aa.u.AvgTokPerSec = TokPerSec(aa.tokOut, aa.tokDurMs)
		aa.u.CacheHitRate = CacheHitRate(aa.u.PromptTokens, aa.u.CacheReadTokens)
		s.ByAccount = append(s.ByAccount, aa.u)
	}
	sort.Slice(s.ByAccount, func(i, j int) bool {
		if s.ByAccount[i].Requests != s.ByAccount[j].Requests {
			return s.ByAccount[i].Requests > s.ByAccount[j].Requests
		}
		return s.ByAccount[i].Account < s.ByAccount[j].Account
	})

	for _, ma := range modelMap {
		if ma.u.Requests > 0 {
			ma.u.AvgLatencyMs = ma.latSumMs / int64(ma.u.Requests)
		}
		ma.u.AvgTokPerSec = TokPerSec(ma.tokOut, ma.tokDurMs)
		ma.u.CacheHitRate = CacheHitRate(ma.u.PromptTokens, ma.u.CacheReadTokens)
		s.ByModel = append(s.ByModel, ma.u)
	}
	sort.Slice(s.ByModel, func(i, j int) bool {
		if s.ByModel[i].Requests != s.ByModel[j].Requests {
			return s.ByModel[i].Requests > s.ByModel[j].Requests
		}
		return s.ByModel[i].Model < s.ByModel[j].Model
	})

	for _, ka := range keyMap {
		if ka.u.Requests > 0 {
			ka.u.AvgLatencyMs = ka.latSumMs / int64(ka.u.Requests)
		}
		ka.u.AvgTokPerSec = TokPerSec(ka.tokOut, ka.tokDurMs)
		ka.u.CacheHitRate = CacheHitRate(ka.u.PromptTokens, ka.u.CacheReadTokens)
		s.ByKey = append(s.ByKey, ka.u)
	}
	sort.Slice(s.ByKey, func(i, j int) bool {
		if s.ByKey[i].Requests != s.ByKey[j].Requests {
			return s.ByKey[i].Requests > s.ByKey[j].Requests
		}
		return s.ByKey[i].Key < s.ByKey[j].Key
	})

	for _, pa := range projMap {
		if pa.u.Requests > 0 {
			pa.u.AvgLatencyMs = pa.latSumMs / int64(pa.u.Requests)
		}
		pa.u.AvgTokPerSec = TokPerSec(pa.tokOut, pa.tokDurMs)
		pa.u.CacheHitRate = CacheHitRate(pa.u.PromptTokens, pa.u.CacheReadTokens)
		s.ByProject = append(s.ByProject, pa.u)
	}
	sort.Slice(s.ByProject, func(i, j int) bool {
		if s.ByProject[i].Requests != s.ByProject[j].Requests {
			return s.ByProject[i].Requests > s.ByProject[j].Requests
		}
		return s.ByProject[i].Project < s.ByProject[j].Project
	})

	// Most recent 50 requests (newest first)
	recentCount := min(recentTotal, maxRecentRecords)
	s.Recent = make([]Record, recentCount)
	for i := range recentCount {
		s.Recent[i] = recentRing[(recentTotal-1-i)%maxRecentRecords]
	}

	return s
}
