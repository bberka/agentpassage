package quota

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/procutil"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/usage"
)

// Window describes one quota window (e.g. 5h / hourly, Weekly / 7d, Monthly / 30d).
type Window struct {
	Label       string     `json:"label"`
	UsedPercent float64    `json:"used_percent"`
	LeftPercent float64    `json:"left_percent"`
	WindowMins  int        `json:"window_mins,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	UsedCount   int        `json:"used_count,omitempty"`
	LimitCount  int        `json:"limit_count,omitempty"`
}

// Quota group IDs for backends that meter model families separately.
const (
	GroupGemini    = "gemini"
	GroupClaudeGPT = "claude-gpt"
)

// QuotaGroup holds the quota windows for one separately metered model family.
type QuotaGroup struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Primary   *Window `json:"primary,omitempty"`
	Secondary *Window `json:"secondary,omitempty"`
}

// GroupForModel returns the quota group ID that meters upstreamModel on backend,
// or "" when the backend or model has no separate group.
func GroupForModel(backend, upstreamModel string) string {
	if backend == "claude" {
		return ModelFamily(upstreamModel)
	}
	if backend != "agy" {
		return ""
	}
	m := strings.ToLower(upstreamModel)
	switch {
	case strings.Contains(m, "claude") || strings.Contains(m, "gpt"):
		return GroupClaudeGPT
	case strings.Contains(m, "gemini") || strings.Contains(m, "orchestrator"):
		return GroupGemini
	default:
		return ""
	}
}

// modelFamilies are the model families a provider can meter with their own
// limit on top of the account-wide windows (e.g. Claude's weekly Fable limit).
var modelFamilies = []string{"fable", "opus", "sonnet", "haiku"}

// ModelFamily returns the model family named in s (a model ID, window label or
// group ID), or "" when s names none.
func ModelFamily(s string) string {
	l := strings.ToLower(s)
	for _, f := range modelFamilies {
		if strings.Contains(l, f) {
			return f
		}
	}
	return ""
}

// ModelUsage is the quota state routing weighs for one model on one account.
type ModelUsage struct {
	UsedPct     float64   // used % to rank accounts by
	HasData     bool      // false when the account reports no window for the model
	Exhausted   bool      // a window that meters the model is fully used
	ResetsAt    time.Time // when the last used-up window resets; zero when unknown
	NextResetAt time.Time // when the model's quota cycle resets next (prefers weekly/monthly over short windows); zero when unknown
}

// UsageForModel returns the quota state for a request to upstreamModel.
//
// agy meters model groups separately, so only the matching group's windows
// count; Gemini ranks by its weekly window because its 5h window refills
// quickly, but a used-up 5h window still marks it exhausted. Other backends
// count every account window plus any model-family window (Fable, Opus, ...)
// that matches the model, and ignore family windows for other models.
func (q AccountQuota) UsageForModel(upstreamModel string, now time.Time) ModelUsage {
	rank, all := q.windowsForModel(upstreamModel)
	var u ModelUsage
	u.UsedPct, u.HasData = maxUsedPercent(rank...)
	var longReset, shortReset time.Time
	for _, w := range all {
		if w == nil {
			continue
		}
		var reset time.Time
		if w.ResetsAt != nil && w.ResetsAt.Year() >= 2000 {
			reset = *w.ResetsAt
			if reset.After(now) {
				if windowClass(w) != "" {
					if longReset.IsZero() || reset.Before(longReset) {
						longReset = reset
					}
				} else if shortReset.IsZero() || reset.Before(shortReset) {
					shortReset = reset
				}
			}
		}
		if w.UsedPercent < 99.95 {
			continue
		}
		if !reset.IsZero() && !reset.After(now) {
			continue // already refilled; the next refresh will show it
		}
		u.Exhausted = true
		if reset.After(u.ResetsAt) {
			u.ResetsAt = reset
		}
	}
	if !longReset.IsZero() {
		u.NextResetAt = longReset
	} else {
		u.NextResetAt = shortReset
	}
	return u
}

func (q AccountQuota) windowsForModel(upstreamModel string) (rank, all []*Window) {
	if q.Source == openCodeGoSource {
		// Go's meters cover paid models only. A free model, a plan with extra
		// usage, and an account whose model list apx has not read yet all keep
		// serving past them. A weekly limit the user set still applies.
		var weekly *Window
		if q.WeeklyLimit > 0 {
			weekly = makeLocalWindow("Weekly", q.Local7d, q.WeeklyLimit, 10080)
		}
		meta, known := q.ModelMeta[upstreamModel]
		if q.ExtraUsage || !known || meta.Free {
			if weekly == nil {
				return nil, nil
			}
			return []*Window{weekly}, []*Window{weekly}
		}
		all := []*Window{q.Primary, q.Secondary}
		for _, g := range q.Groups {
			if g.ID != "" {
				all = append(all, g.Primary, g.Secondary)
			}
		}
		if weekly != nil {
			all = append(all, weekly)
		}
		return all, all
	}
	if q.Backend == "agy" && len(q.Groups) > 0 {
		gid := GroupForModel(q.Backend, upstreamModel)
		if gid == "" {
			all = []*Window{q.Primary, q.Secondary}
			return all, all
		}
		for _, g := range q.Groups {
			if g.ID != gid {
				continue
			}
			all = []*Window{g.Primary, g.Secondary}
			if gid == GroupGemini && g.Secondary != nil {
				return []*Window{g.Secondary}, all
			}
			return all, all
		}
		return nil, nil
	}
	family := ModelFamily(upstreamModel)
	add := func(w *Window, scope string) {
		if w == nil {
			return
		}
		if f := ModelFamily(scope + " " + w.Label); f != "" && f != family {
			return
		}
		all = append(all, w)
	}
	add(q.Primary, "")
	add(q.Secondary, "")
	for _, g := range q.Groups {
		add(g.Primary, g.ID)
		add(g.Secondary, g.ID)
	}
	return all, all
}

func maxUsedPercent(windows ...*Window) (used float64, ok bool) {
	for _, w := range windows {
		if w != nil {
			used = math.Max(used, w.UsedPercent)
			ok = true
		}
	}
	return used, ok
}

// Balance is a prepaid credit balance left on an account.
type Balance struct {
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
}

// AccountQuota holds live provider subscription limits (when supported) plus local rolling counts.
type AccountQuota struct {
	AccountID   string       `json:"account_id"`
	AccountName string       `json:"account_name"`
	Backend     string       `json:"backend"`
	Kind        string       `json:"kind"`
	Source      string       `json:"source"` // "<provider>-live", "headers-live", "claude-logs", "local-budget", "local-tracked", "unavailable"
	PlanType    string       `json:"plan_type,omitempty"`
	Credits     string       `json:"credits,omitempty"`
	Balances    []Balance    `json:"balances,omitempty"`
	Primary     *Window      `json:"primary,omitempty"`
	Secondary   *Window      `json:"secondary,omitempty"`
	Groups      []QuotaGroup `json:"groups,omitempty"`
	// ModelMeta is the provider model list's cost and training data, keyed by
	// upstream model ID. Go uses it to keep free models out of its meters.
	ModelMeta   map[string]config.ModelMeta `json:"model_meta,omitempty"`
	ExtraUsage  bool                        `json:"extra_usage,omitempty"` // Go serves past its meters from Console credit
	Local1h     int                         `json:"local_1h_reqs"`
	Local5h     int                         `json:"local_5h_reqs"`
	Local24h    int                         `json:"local_24h_reqs"`
	Local7d     int                         `json:"local_7d_reqs"`
	Tokens5h    int                         `json:"tokens_5h"`
	Tokens7d    int                         `json:"tokens_7d"`
	HourlyLimit int                         `json:"hourly_limit,omitempty"`
	DailyLimit  int                         `json:"daily_limit,omitempty"`
	WeeklyLimit int                         `json:"weekly_limit,omitempty"`
	CheckedAt   time.Time                   `json:"checked_at"`
	Error       string                      `json:"error,omitempty"`
}

type Report struct {
	UpdatedAt time.Time      `json:"updated_at"`
	Accounts  []AccountQuota `json:"accounts"`
}

// Fetcher collects provider subscription limits and balances (CLI and HTTP
// endpoints, Claude's local JSONL logs, and live rate-limit response headers)
// and merges them with local usage.
type Fetcher struct {
	mu          sync.RWMutex
	dataDir     string
	getAccounts func() []config.AccountConfig
	getUsage    func() usage.Summary
	getSecret   func(accountID string) string
	cache       map[string]AccountQuota
	headerCache map[string]AccountQuota
	updatedAt   time.Time
	stopCh      chan struct{}
	stopCtx     context.Context
	stopCancel  context.CancelFunc
	stopOnce    sync.Once
	running     bool
	onRefresh   func(Report)
}

// SetOnRefresh registers fn to run with the fresh report after each RefreshAll.
func (f *Fetcher) SetOnRefresh(fn func(Report)) {
	f.mu.Lock()
	f.onRefresh = fn
	f.mu.Unlock()
}

func New(dataDir string, getAccounts func() []config.AccountConfig, getUsage func() usage.Summary, getSecret func(accountID string) string) *Fetcher {
	stopCtx, stopCancel := context.WithCancel(context.Background())
	f := &Fetcher{
		dataDir:     dataDir,
		getAccounts: getAccounts,
		getUsage:    getUsage,
		getSecret:   getSecret,
		cache:       make(map[string]AccountQuota),
		headerCache: make(map[string]AccountQuota),
		stopCh:      make(chan struct{}),
		stopCtx:     stopCtx,
		stopCancel:  stopCancel,
	}
	if dataDir != "" {
		f.loadSharedCache()
	}
	return f
}

// RecordHTTPHeaders updates live rate-limit windows captured from upstream HTTP API responses.
func (f *Fetcher) RecordHTTPHeaders(acct config.AccountConfig, h http.Header) {
	prim, sec, ok := ParseHTTPHeaders(h, time.Now())
	if !ok {
		return
	}
	f.mu.Lock()
	f.headerCache[acct.ID] = AccountQuota{
		AccountID:   acct.ID,
		AccountName: acct.Backend + "/" + acct.Name,
		Backend:     acct.Backend,
		Kind:        acct.Kind,
		Source:      "headers-live",
		PlanType:    "api",
		Primary:     prim,
		Secondary:   sec,
		CheckedAt:   time.Now(),
	}
	f.mu.Unlock()
}

func (f *Fetcher) Start() {
	f.mu.Lock()
	if f.running {
		f.mu.Unlock()
		return
	}
	f.running = true
	f.mu.Unlock()

	go func() {
		select {
		case <-time.After(12 * time.Second):
		case <-f.stopCh:
			return
		}
		for {
			// No overall deadline: RefreshAll bounds each account on its own,
			// and Stop() cancels stopCtx to abort in-flight probes cleanly.
			ctx := f.stopCtx
			if ctx == nil {
				ctx = context.Background()
			}
			f.refreshAllShared(ctx, sharedQuotaFreshTTL)

			select {
			case <-time.After(5 * time.Minute):
			case <-f.stopCh:
				return
			}
		}
	}()
}

func (f *Fetcher) Stop() {
	f.stopOnce.Do(func() {
		if f.stopCancel != nil {
			f.stopCancel()
		}
		close(f.stopCh)
	})
}

// accountRefreshTimeout bounds one account's check within RefreshAll.
// Large enough for a 25s `agy /usage` probe plus one cold-start retry.
const accountRefreshTimeout = 60 * time.Second

// RefreshAll queries live subscription limits across enabled accounts concurrently (bounded to 4 workers).
// Each account gets its own timeout, counted from when a worker picks it up.
func (f *Fetcher) RefreshAll(ctx context.Context) Report {
	accts := f.getAccounts()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, acct := range accts {
		if !acct.Enabled {
			continue
		}
		wg.Add(1)
		go func(a config.AccountConfig) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			actx, cancel := context.WithTimeout(ctx, accountRefreshTimeout)
			defer cancel()
			f.refreshOne(actx, a)
		}(acct)
	}
	wg.Wait()

	f.mu.Lock()
	f.updatedAt = time.Now()
	hook := f.onRefresh
	f.mu.Unlock()
	f.saveSharedCache()
	rep := f.Report()
	if hook != nil {
		hook(rep)
	}
	return rep
}

// RefreshOne queries live subscription quota for a single enabled account if its CLI supports it.
func (f *Fetcher) RefreshOne(ctx context.Context, acct config.AccountConfig) AccountQuota {
	q := f.refreshOne(ctx, acct)
	f.saveSharedCache()
	return q
}

func (f *Fetcher) refreshOne(ctx context.Context, acct config.AccountConfig) AccountQuota {
	if !acct.Enabled {
		f.mu.Lock()
		delete(f.cache, acct.ID)
		delete(f.headerCache, acct.ID)
		f.mu.Unlock()
		return AccountQuota{}
	}
	q := AccountQuota{
		AccountID:   acct.ID,
		AccountName: acct.Backend + "/" + acct.Name,
		Backend:     acct.Backend,
		Kind:        acct.Kind,
		CheckedAt:   time.Now(),
	}

	secretKey := ""
	if f.getSecret != nil {
		secretKey = f.getSecret(acct.ID)
	}

	if acct.Sandbox != "" && sandbox.Unsupported(acct.Backend, nil) != "" && (acct.Kind == config.KindACP || acct.Kind == config.KindCLI) {
		// The check would start the agent, which cannot be sandboxed.
		q.Source = "local-tracked"
		q.Error = "sandbox not supported for this agent yet"
		return q
	}

	switch acct.Backend {
	case "agy":
		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			live, err := fetchAgyQuota(ctx, acct, f.dataDir)
			if err != nil {
				q.Source = "local-tracked"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		}
	case "codex":
		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			live, err := fetchCodexQuota(ctx, acct, f.dataDir)
			if err != nil {
				q.Source = "unavailable"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		}
	case "grok":
		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			live, err := fetchGrokQuota(ctx, acct, f.dataDir)
			if err != nil {
				q.Source = "local-tracked"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		}
	case "claude":
		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			cl := scanClaudeLocalUsage(acct, f.dataDir, time.Now())
			if live, err := fetchClaudeQuota(ctx, acct, f.dataDir); err == nil {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
				if cl.ScannedOK {
					q.Local5h = cl.Msgs5h
					q.Local7d = cl.Msgs7d
					q.Tokens5h = cl.Tokens5h
					q.Tokens7d = cl.Tokens7d
				}
			} else if cl.ScannedOK {
				q.Source = "claude-logs"
				q.PlanType = "claude"
				q.Local5h = cl.Msgs5h
				q.Local7d = cl.Msgs7d
				q.Tokens5h = cl.Tokens5h
				q.Tokens7d = cl.Tokens7d
				q.Credits = fmt.Sprintf("5h: %s tok · 7d: %s tok", usage.FormatCount(cl.Tokens5h), usage.FormatCount(cl.Tokens7d))
				q.Error = err.Error()
			} else {
				q.Source = "local-tracked"
				q.Error = err.Error()
			}
		}
	case "deepseek":
		if acct.Kind == config.KindAPIKey && secretKey != "" {
			live, err := fetchDeepSeekBalance(ctx, acct, secretKey)
			if err != nil {
				q.Source = "local-tracked"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		} else {
			q.Source = "local-tracked"
		}
	case "openrouter":
		if acct.Kind == config.KindAPIKey && secretKey != "" {
			live, err := fetchOpenRouterQuota(ctx, acct, secretKey)
			if err != nil {
				q.Source = "local-tracked"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		} else {
			q.Source = "local-tracked"
		}
	case "opencode-go":
		if acct.Kind == config.KindAPIKey && secretKey != "" {
			live, err := fetchOpenCodeGoQuota(ctx, acct, secretKey)
			if err != nil {
				q.Source = "local-tracked"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		} else {
			q.Source = "local-tracked"
		}
	case "vercel-token-pass":
		if acct.Kind == config.KindAPIKey && secretKey != "" {
			live, err := fetchVercelQuota(ctx, acct, secretKey)
			if err != nil {
				q.Source = "local-tracked"
				q.Error = err.Error()
			} else {
				q = live
				q.AccountID = acct.ID
				q.AccountName = acct.Backend + "/" + acct.Name
				q.Backend = acct.Backend
				q.Kind = acct.Kind
				q.CheckedAt = time.Now()
			}
		} else {
			q.Source = "local-tracked"
		}
	default:
		q.Source = "local-tracked"
	}

	q.ExtraUsage = acct.ExtraUsage
	q.ModelMeta = cloneModelMeta(acct.ModelMeta)

	f.mu.Lock()
	if prev, ok := f.cache[acct.ID]; ok {
		q = keepStaleQuota(prev, q, time.Now())
	}
	f.cache[acct.ID] = q
	f.mu.Unlock()
	return q
}

func quotaHasWindows(q AccountQuota) bool {
	if q.Primary != nil || q.Secondary != nil {
		return true
	}
	for _, g := range q.Groups {
		if g.Primary != nil || g.Secondary != nil {
			return true
		}
	}
	return false
}

func quotaHasActiveWindow(q AccountQuota, now time.Time) bool {
	active := func(w *Window) bool {
		return w != nil && (w.ResetsAt == nil || w.ResetsAt.After(now))
	}
	if active(q.Primary) || active(q.Secondary) {
		return true
	}
	for _, g := range q.Groups {
		if active(g.Primary) || active(g.Secondary) {
			return true
		}
	}
	return false
}

// keepStaleQuota preserves previously fetched live windows when a refresh fails
// transiently or returns "unavailable" with no windows, so exhausted accounts
// are not briefly re-enabled by a timeout or network blip.
func keepStaleQuota(prev, cur AccountQuota, now time.Time) AccountQuota {
	if quotaHasWindows(cur) {
		return cur
	}
	if cur.Error == "" && cur.Source != "unavailable" {
		return cur
	}
	if !quotaHasWindows(prev) || !quotaHasActiveWindow(prev, now) {
		return cur
	}
	merged := prev
	merged.AccountID = cur.AccountID
	merged.AccountName = cur.AccountName
	merged.Backend = cur.Backend
	merged.Kind = cur.Kind
	merged.ExtraUsage = cur.ExtraUsage
	merged.ModelMeta = cur.ModelMeta
	merged.CheckedAt = cur.CheckedAt
	merged.Error = cur.Error
	return merged
}

// Report returns the merged subscription limits + local rolling usage for all enabled accounts.
func (f *Fetcher) Report() Report {
	return f.report(true)
}

// CachedReport returns the cached provider and HTTP header quota limits for all
// enabled accounts without computing local rolling usage summaries.
func (f *Fetcher) CachedReport() Report {
	return f.report(false)
}

func (f *Fetcher) report(includeUsage bool) Report {
	accts := f.getAccounts()
	var usageByKey map[string]usage.AccountUsage
	if includeUsage && f.getUsage != nil {
		sum := f.getUsage()
		usageByKey = make(map[string]usage.AccountUsage, len(sum.ByAccount))
		for _, u := range sum.ByAccount {
			usageByKey[u.Account] = u
		}
	}

	f.mu.RLock()
	updatedAt := f.updatedAt
	out := make([]AccountQuota, 0, len(accts))
	for _, a := range accts {
		if !a.Enabled {
			continue
		}
		key := a.Backend + "/" + a.Name
		q, ok := f.cache[a.ID]
		if !ok {
			q = AccountQuota{
				AccountID:   a.ID,
				AccountName: key,
				Backend:     a.Backend,
				Kind:        a.Kind,
				Source:      "local-tracked",
			}
		} else {
			q.AccountName = key
		}
		if u, okU := usageByKey[key]; okU {
			q.Local1h = max(q.Local1h, u.Reqs1h)
			q.Local5h = max(q.Local5h, u.Reqs5h)
			q.Local24h = max(q.Local24h, u.Reqs24h)
			q.Local7d = max(q.Local7d, u.Reqs7d)
			q.Tokens5h = max(q.Tokens5h, u.Tokens5h)
			q.Tokens7d = max(q.Tokens7d, u.Tokens7d)
		}
		// Merge live HTTP rate-limit headers (Anthropic 5h/7d, OpenAI/Groq/Mistral x-ratelimit-*) if captured.
		if hq, okH := f.headerCache[a.ID]; okH {
			if q.Primary == nil && hq.Primary != nil {
				q.Primary = hq.Primary
				if q.Source == "" || q.Source == "local-tracked" {
					q.Source = hq.Source
				}
			}
			if q.Secondary == nil && hq.Secondary != nil {
				q.Secondary = hq.Secondary
			}
		}
		q.HourlyLimit = a.HourlyLimit
		q.DailyLimit = a.DailyLimit
		q.WeeklyLimit = a.WeeklyLimit
		q.ExtraUsage = a.ExtraUsage
		q.ModelMeta = cloneModelMeta(a.ModelMeta)

		// Populate local budget windows if the provider did not return live quota percentages.
		if q.Primary == nil && a.HourlyLimit > 0 {
			q.Primary = makeLocalWindow("Hourly", q.Local1h, a.HourlyLimit, 60)
			if q.Source == "" || q.Source == "local-tracked" {
				q.Source = "local-budget"
			}
		} else if q.Primary == nil && a.DailyLimit > 0 {
			q.Primary = makeLocalWindow("Daily", q.Local24h, a.DailyLimit, 1440)
			if q.Source == "" || q.Source == "local-tracked" {
				q.Source = "local-budget"
			}
		}
		if q.Secondary == nil && a.WeeklyLimit > 0 {
			q.Secondary = makeLocalWindow("Weekly", q.Local7d, a.WeeklyLimit, 10080)
			if q.Source == "" || q.Source == "local-tracked" {
				q.Source = "local-budget"
			}
		}
		out = append(out, q)
	}
	f.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].AccountName < out[j].AccountName
	})

	return Report{
		UpdatedAt: updatedAt,
		Accounts:  out,
	}
}

func cloneModelMeta(meta map[string]config.ModelMeta) map[string]config.ModelMeta {
	if meta == nil {
		return nil
	}
	out := make(map[string]config.ModelMeta, len(meta))
	maps.Copy(out, meta)
	return out
}

func makeLocalWindow(label string, used, limit, mins int) *Window {
	pct := 0.0
	if limit > 0 {
		pct = math.Min(100, float64(used)*100.0/float64(limit))
	}
	return &Window{
		Label:       label,
		UsedPercent: math.Round(pct*10) / 10,
		LeftPercent: math.Round((100.0-pct)*10) / 10,
		WindowMins:  mins,
		UsedCount:   used,
		LimitCount:  limit,
	}
}

// --- Official Codex App-Server `account/rateLimits/read` ---

type codexRateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins int     `json:"windowDurationMins"`
	ResetsAt           int64   `json:"resetsAt"`
}

type codexRateLimitsPayload struct {
	RateLimits *struct {
		PlanType  string                `json:"planType"`
		Primary   *codexRateLimitWindow `json:"primary"`
		Secondary *codexRateLimitWindow `json:"secondary"`
		Credits   *struct {
			HasCredits bool    `json:"hasCredits"`
			Unlimited  bool    `json:"unlimited"`
			Balance    *string `json:"balance"`
		} `json:"credits"`
	} `json:"rateLimits"`
	RateLimitResetCredits *struct {
		AvailableCount int `json:"availableCount"`
	} `json:"rateLimitResetCredits"`
}

// ParseCodexRateLimits decodes the JSON-RPC result object from `codex app-server` `account/rateLimits/read`.
func ParseCodexRateLimits(raw []byte) (AccountQuota, error) {
	var p codexRateLimitsPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return AccountQuota{}, err
	}
	if p.RateLimits == nil {
		return AccountQuota{}, fmt.Errorf("codex returned empty rateLimits")
	}
	q := AccountQuota{
		Source:   "codex-live",
		PlanType: p.RateLimits.PlanType,
	}
	if p.RateLimits.Primary != nil {
		q.Primary = convertCodexWindow(p.RateLimits.Primary)
	}
	if p.RateLimits.Secondary != nil {
		q.Secondary = convertCodexWindow(p.RateLimits.Secondary)
	}
	var credParts []string
	if p.RateLimits.Credits != nil {
		if p.RateLimits.Credits.Unlimited {
			credParts = append(credParts, "unlimited")
		} else if p.RateLimits.Credits.Balance != nil && *p.RateLimits.Credits.Balance != "" {
			credParts = append(credParts, *p.RateLimits.Credits.Balance)
		}
	}
	if p.RateLimitResetCredits != nil && p.RateLimitResetCredits.AvailableCount > 0 {
		credParts = append(credParts, fmt.Sprintf("%d reset credit", p.RateLimitResetCredits.AvailableCount))
	}
	q.Credits = strings.Join(credParts, " · ")
	return q, nil
}

func convertCodexWindow(w *codexRateLimitWindow) *Window {
	used := math.Max(0, math.Min(100, w.UsedPercent))
	win := &Window{
		Label:       FormatWindowLabel(w.WindowDurationMins),
		UsedPercent: math.Round(used*10) / 10,
		LeftPercent: math.Round((100.0-used)*10) / 10,
		WindowMins:  w.WindowDurationMins,
	}
	if w.ResetsAt > 0 {
		t := time.Unix(w.ResetsAt, 0)
		win.ResetsAt = &t
	}
	return win
}

func fetchCodexQuota(ctx context.Context, acct config.AccountConfig, dataDir string) (AccountQuota, error) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		return AccountQuota{}, fmt.Errorf("codex binary not on PATH")
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	env := checkEnv(acct)
	if !acct.UseHostProfile {
		pdir, err := config.ProfileDir(dataDir, acct.Backend, acct.Name)
		if err != nil {
			return AccountQuota{}, err
		}
		env = setEnvVar(env, "CODEX_HOME", pdir)
	}
	for k, v := range acct.CustomEnv {
		env = setEnvVar(env, k, v)
	}
	argv, env, err := sandboxed(acct, dataDir, []string{bin, "app-server"}, env)
	if err != nil {
		return AccountQuota{}, err
	}
	cmd := procutil.HideWindow(exec.CommandContext(qctx, argv[0], argv[1:]...))
	cmd.Env = env
	cmd.WaitDelay = time.Second

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return AccountQuota{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return AccountQuota{}, err
	}
	if err := cmd.Start(); err != nil {
		return AccountQuota{}, err
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	reqPayload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"apx","version":"0.1.0"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read","params":{}}` + "\n"
	if _, err := stdin.Write([]byte(reqPayload)); err != nil {
		return AccountQuota{}, err
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var envMsg struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &envMsg); err != nil {
			continue
		}
		if strings.TrimSpace(string(envMsg.ID)) != "2" {
			continue
		}
		if envMsg.Error != nil {
			return AccountQuota{}, fmt.Errorf("%s", envMsg.Error.Message)
		}
		return ParseCodexRateLimits(envMsg.Result)
	}
	if err := sc.Err(); err != nil {
		return AccountQuota{}, err
	}
	return AccountQuota{}, fmt.Errorf("codex app-server closed before returning rateLimits")
}

// --- Grok: billing endpoint, then `grok usage --json` ---

func fetchGrokQuota(ctx context.Context, acct config.AccountConfig, dataDir string) (AccountQuota, error) {
	env := checkEnv(acct)
	if !acct.UseHostProfile {
		pdir, err := config.ProfileDir(dataDir, acct.Backend, acct.Name)
		if err != nil {
			return AccountQuota{}, err
		}
		env = setEnvVar(env, "HOME", pdir)
		env = setEnvVar(env, "XDG_CONFIG_HOME", pdir+"/.config")
	}
	for k, v := range acct.CustomEnv {
		env = setEnvVar(env, k, v)
	}

	q, billErr := fetchGrokBilling(ctx, acct, dataDir, env)
	if billErr == nil {
		return q, nil
	}

	// Older plans and API-key logins: ask the CLI.
	bin, err := exec.LookPath("grok")
	if err != nil {
		return AccountQuota{}, billErr
	}
	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	argv, env, err := sandboxed(acct, dataDir, []string{bin, "usage", "--json"}, env)
	if err != nil {
		return AccountQuota{}, billErr
	}
	cmd := procutil.HideWindow(exec.CommandContext(qctx, argv[0], argv[1:]...))
	cmd.Env = env
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return AccountQuota{}, billErr
	}
	return ParseGrokUsageJSON(out)
}

// ParseGrokUsageJSON extracts primary/secondary usage windows from `grok usage --json` output.
func ParseGrokUsageJSON(raw []byte) (AccountQuota, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return AccountQuota{}, err
	}
	q := AccountQuota{Source: "grok-live"}
	if pt, ok := obj["plan"].(string); ok {
		q.PlanType = pt
	} else if pt, ok := obj["planType"].(string); ok {
		q.PlanType = pt
	}
	if w := extractGenericWindow(obj, "hourly", "5h", "primary"); w != nil {
		q.Primary = w
	}
	if w := extractGenericWindow(obj, "weekly", "7d", "secondary"); w != nil {
		q.Secondary = w
	}
	if q.Primary == nil && q.Secondary == nil {
		if pct, ok := asFloat(obj["used_percent"]); ok {
			q.Primary = &Window{Label: "Plan", UsedPercent: pct, LeftPercent: math.Max(0, 100-pct)}
		}
	}
	return q, nil
}

func extractGenericWindow(root map[string]any, keys ...string) *Window {
	for _, k := range keys {
		sub, ok := root[k].(map[string]any)
		if !ok {
			continue
		}
		used, okU := asFloat(sub["used_percent"])
		if !okU {
			used, okU = asFloat(sub["usedPercent"])
		}
		if !okU {
			if rem, okR := asFloat(sub["remaining_percent"]); okR {
				used = 100 - rem
				okU = true
			}
		}
		if !okU {
			continue
		}
		used = math.Max(0, math.Min(100, used))
		lbl := strings.ToUpper(k[:1]) + k[1:]
		if mins, okM := asFloat(sub["windowDurationMins"]); okM && mins > 0 {
			lbl = FormatWindowLabel(int(mins))
		}
		w := &Window{
			Label:       lbl,
			UsedPercent: math.Round(used*10) / 10,
			LeftPercent: math.Round((100-used)*10) / 10,
		}
		if ts, okT := asFloat(sub["resetsAt"]); okT && ts > 0 {
			t := time.Unix(int64(ts), 0)
			w.ResetsAt = &t
		} else if s, okS := sub["resets_at"].(string); okS {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				w.ResetsAt = &t
			}
		}
		return w
	}
	return nil
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

// FormatWindowLabel converts a window duration in minutes into a human label.
func FormatWindowLabel(mins int) string {
	switch {
	case mins <= 0:
		return "Limit"
	case mins <= 60:
		return "1h"
	case mins < 1440:
		if mins%60 == 0 {
			return fmt.Sprintf("%dh", mins/60)
		}
		return fmt.Sprintf("%dm", mins)
	case mins <= 1500:
		return "Daily"
	case mins <= 10500:
		return "Weekly"
	default:
		days := int(math.Round(float64(mins) / 1440.0))
		if days >= 28 && days <= 31 {
			return "Monthly"
		}
		return fmt.Sprintf("%dd", days)
	}
}

// FormatResetIn formats the time remaining until a quota window resets.
func FormatResetIn(resetsAt *time.Time, now time.Time) string {
	if resetsAt == nil || resetsAt.IsZero() {
		return ""
	}
	d := resetsAt.Sub(now)
	if d <= 0 {
		return "now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", max(int(d.Minutes()), 1))
	}
	if d < 48*time.Hour {
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		if m > 0 {
			return fmt.Sprintf("%dh %dm", h, m)
		}
		return fmt.Sprintf("%dh", h)
	}
	days := int(d.Hours()) / 24
	hrs := int(d.Hours()) % 24
	if hrs > 0 && days < 7 {
		return fmt.Sprintf("%dd %dh", days, hrs)
	}
	return fmt.Sprintf("%dd", days)
}

func setEnvVar(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			out = append(out, prefix+val)
			replaced = true
		} else {
			out = append(out, kv)
		}
	}
	if !replaced {
		out = append(out, prefix+val)
	}
	return out
}
