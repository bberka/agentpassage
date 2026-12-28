package pool

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/quota"
)

type AccountState string

const (
	StateReady       AccountState = "ready"
	StateBusy        AccountState = "busy"
	StateCoolingDown AccountState = "cooling_down"
	StateOffHours    AccountState = "off_hours"
	StateLoginNeeded AccountState = "login_needed"
	StateDisabled    AccountState = "disabled"
)

// latencyEWMAWeight is the weight given to the newest latency sample.
const latencyEWMAWeight = 0.3

var (
	ErrNoAvailableAccount = errors.New("no available account for request")
	// ErrSessionWaitForReset marks a request refused because its conversation's
	// account has no quota left and the conversation must not switch accounts.
	ErrSessionWaitForReset = errors.New("conversation's account has no quota left")
	ErrStrategyOptInNeeded = errors.New("round-robin and least-busy are intended for API-key pools and can cause bans on subscription (ACP/CLI) accounts; use failover or acknowledge the risk in Routing settings")
)

type HealthBanner struct {
	AccountID   string    `json:"account_id"`
	AccountName string    `json:"account_name"`
	Severity    string    `json:"severity"` // "critical", "warning"
	Message     string    `json:"message"`
	Time        time.Time `json:"time"`
}

type AccountSnapshot struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Kind           string       `json:"kind"`
	Backend        string       `json:"backend"`
	Enabled        bool         `json:"enabled"`
	State          AccountState `json:"state"`
	InFlight       int          `json:"in_flight"`
	MaxConcurrency int          `json:"max_concurrency"`
	TotalRequests  int64        `json:"total_requests"`
	TotalErrors    int64        `json:"total_errors"`
	HourRequests   int          `json:"hour_requests"`
	DayRequests    int          `json:"day_requests"`
	HourlyLimit    int          `json:"hourly_limit,omitempty"`
	DailyLimit     int          `json:"daily_limit,omitempty"`
	CooldownUntil  *time.Time   `json:"cooldown_until,omitempty"`
	ActiveHours    string       `json:"active_hours,omitempty"`
	NextActiveAt   *time.Time   `json:"next_active_at,omitempty"`
	LastUsedAt     *time.Time   `json:"last_used_at,omitempty"`
	LastError      string       `json:"last_error,omitempty"`
	AutoDisabled   bool         `json:"auto_disabled,omitempty"`
	Banner         string       `json:"banner,omitempty"`
}

type runtimeState struct {
	inFlight           int
	totalRequests      int64
	totalErrors        int64
	requestTimestamps  []time.Time
	cooldownUntil      time.Time
	groupCooldowns     map[string]time.Time // quota group -> cooldown end
	group429           map[string]int       // quota group -> consecutive 429s
	ewmaLatencyMs      float64              // 0 until measured
	consecutive429     int
	consecutive5xx     int
	consecutiveAuthErr int
	loginNeeded        bool
	loginIssue         string // set by the login check: the account holds no usable login of its own
	autoDisabled       bool
	banner             string
	lastUsedAt         time.Time
	lastError          string
	activeHours        *config.ActiveHoursSchedule
}

// Manager tracks health, concurrency, rate-limit cooldowns, budgets, and selection state across all accounts.
type Manager struct {
	mu              sync.Mutex
	now             func() time.Time
	accounts        map[string]*config.AccountConfig
	states          map[string]*runtimeState
	stickyMap       map[string]sessionPin // sessionKey -> accountID + timestamp
	sessionPins     map[string]sessionPin
	rrCursor        map[string]int // ruleKey -> round-robin index
	onAutoDisable   func(accountID, reason string)
	loginCheck      func([]config.AccountConfig) map[string]string
	loginCheckGen   uint64
	lastLoginCheck  time.Time
	onLoginRestored func(acct config.AccountConfig)
	selectEnricher  SelectEnricher
	order           map[string]int // account ID -> position in the config
}

// SelectEnricher populates live routing context (quota usage/exhaustion,
// usage limit blocks, USD budget checks, and session wait policy) on req
// before Acquire, Preview, or Explain evaluates candidates. It is invoked
// without holding Manager.mu.
type SelectEnricher func(req *SelectRequest, now time.Time)

func NewManager(accounts []config.AccountConfig) *Manager {
	m := &Manager{
		now:         time.Now,
		accounts:    make(map[string]*config.AccountConfig),
		states:      make(map[string]*runtimeState),
		stickyMap:   make(map[string]sessionPin),
		sessionPins: make(map[string]sessionPin),
		rrCursor:    make(map[string]int),
		order:       make(map[string]int),
	}
	m.SyncAccounts(accounts)
	return m
}

func (m *Manager) SetNowFunc(fn func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = fn
}

func (m *Manager) SetAutoDisableHook(fn func(accountID, reason string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onAutoDisable = fn
}

// SetSelectEnricher registers an optional hook that enriches every
// SelectRequest before Acquire, Preview, and Explain run selection.
func (m *Manager) SetSelectEnricher(fn SelectEnricher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.selectEnricher = fn
}

// SyncAccounts updates account configs while preserving live health counters.
func (m *Manager) SyncAccounts(accounts []config.AccountConfig) {
	m.mu.Lock()
	seen := make(map[string]bool, len(accounts))
	for i := range accounts {
		a := accounts[i]
		cp := a
		seen[a.ID] = true
		m.accounts[a.ID] = &cp
		m.order[a.ID] = i
		st, ok := m.states[a.ID]
		if !ok {
			st = &runtimeState{}
			m.states[a.ID] = st
		}
		if sched, err := config.ParseActiveHours(a.ActiveHours); err == nil {
			st.activeHours = sched
		} else {
			st.activeHours = nil
		}
		// If account is enabled, clear any stale auto-disable / auth banner state
		// (including banners loaded from DisabledReason on daemon startup).
		if a.Enabled {
			if st.autoDisabled || st.loginNeeded || st.banner != "" {
				st.autoDisabled = false
				st.loginNeeded = false
				st.consecutiveAuthErr = 0
				st.banner = ""
			}
		} else if a.DisabledReason != "" {
			st.banner = a.DisabledReason
		} else {
			st.banner = ""
		}
	}
	for id := range m.accounts {
		if !seen[id] {
			delete(m.accounts, id)
			delete(m.states, id)
		}
	}
	m.loginCheckGen++
	m.mu.Unlock()
	m.runLoginCheck(true)
}

func (m *Manager) pruneTimestampsLocked(st *runtimeState, now time.Time) (hourCount, dayCount int) {
	cutoffDay := now.Add(-24 * time.Hour)
	cutoffHour := now.Add(-1 * time.Hour)
	kept := st.requestTimestamps[:0]
	for _, ts := range st.requestTimestamps {
		if ts.After(cutoffDay) {
			kept = append(kept, ts)
			dayCount++
			if ts.After(cutoffHour) {
				hourCount++
			}
		}
	}
	st.requestTimestamps = kept
	return hourCount, dayCount
}

func (m *Manager) stateLocked(a *config.AccountConfig, st *runtimeState, now time.Time) AccountState {
	// A missing or duplicate login is a fact about the account, so it shows even
	// when the account was switched off after repeated 401s.
	if st.loginIssue != "" {
		return StateLoginNeeded
	}
	if !a.Enabled || st.autoDisabled {
		return StateDisabled
	}
	if st.loginNeeded {
		return StateLoginNeeded
	}
	if st.activeHours != nil && st.activeHours.BlocksWholeAccount(a) && !st.activeHours.IsActive(now) {
		return StateOffHours
	}
	if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
		return StateCoolingDown
	}
	if st.inFlight >= a.MaxConcurrency {
		return StateBusy
	}
	return StateReady
}

func (m *Manager) isEligibleLocked(a *config.AccountConfig, st *runtimeState, quotaGroup, upstreamModel string, now time.Time) (bool, string) {
	if !a.Enabled || st.autoDisabled {
		return false, "disabled"
	}
	if st.loginNeeded || st.loginIssue != "" {
		return false, "login needed"
	}
	if st.activeHours != nil && st.activeHours.AppliesTo(a.Backend, upstreamModel) && !st.activeHours.IsActive(now) {
		next := st.activeHours.NextActiveAt(now)
		if !next.IsZero() {
			return false, "outside active hours, opens in " + quota.FormatResetIn(&next, now)
		}
		return false, "outside active hours"
	}
	if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
		return false, "cooling down for " + quota.FormatResetIn(&st.cooldownUntil, now)
	}
	if until := st.groupCooldowns[quotaGroup]; quotaGroup != "" && now.Before(until) {
		return false, fmt.Sprintf("%s cooling down for %s", quotaGroup, quota.FormatResetIn(&until, now))
	}
	if st.inFlight >= a.MaxConcurrency {
		return false, "at concurrency cap"
	}
	hourCount, dayCount := m.pruneTimestampsLocked(st, now)
	if a.HourlyLimit > 0 && hourCount >= a.HourlyLimit {
		return false, "hourly budget reached"
	}
	if a.DailyLimit > 0 && dayCount >= a.DailyLimit {
		return false, "daily budget reached"
	}
	return true, ""
}

type SelectRequest struct {
	RuleKey                  string
	Strategy                 string
	Backend                  string // optional: upstream backend ID for quota/limit enrichment
	UpstreamModel            string // optional: upstream model ID for quota/limit enrichment
	CandidateIDs             []string
	SessionKey               string
	SubscriptionWarningAcked bool
	ExcludeIDs               map[string]bool
	BudgetExceededIDs        map[string]bool
	QuotaUsedPct             map[string]float64 // accountID -> highest used % across quota windows
	// QuotaResetsAt maps accountID -> when the account's quota cycle for the
	// requested model resets next. Among eligible subscription accounts, the one
	// resetting soonest is prioritized so expiring quota is used first.
	QuotaResetsAt     map[string]time.Time
	QuotaThresholdPct int    // prefer accounts with QuotaUsedPct < threshold when > 0
	QuotaGroup        string // model family being requested; "" ignores group cooldowns
	// QuotaExhausted lists accounts whose quota for the requested model is used
	// up, with the reset time (zero when unknown). New conversations skip them.
	QuotaExhausted map[string]time.Time
	// LimitReached lists accounts that used up the user's own usage limit. They
	// are never used until it ends.
	LimitReached map[string]LimitBlock
	// WaitForResetWhenExhausted keeps a conversation on its pinned account and
	// fails with ErrSessionWaitForReset until the quota resets instead of
	// switching to another eligible account. Off by default.
	WaitForResetWhenExhausted bool
}

// LimitBlock is why and until when a usage limit keeps an account unused.
type LimitBlock struct {
	Reason string
	Until  time.Time
}

// ErrUsageLimit marks a request that only usage limits kept from running.
var ErrUsageLimit = errors.New("usage limit reached")

func usageLimitError(b LimitBlock, now time.Time) error {
	return &backend.BackendError{
		Kind:       backend.ErrKindRateLimit,
		StatusCode: 429,
		RetryAfter: max(int(b.Until.Sub(now).Seconds()), 1),
		Message:    fmt.Sprintf("%s, %s left (raise it with `apx limits`)", b.Reason, quota.FormatResetIn(&b.Until, now)),
		Cause:      ErrUsageLimit,
	}
}

// sessionPin records the account a conversation last succeeded on.
type sessionPin struct {
	accountID string
	at        time.Time
}

const (
	maxSessionPins = 4096
	sessionPinTTL  = 7 * 24 * time.Hour
)

func sessionPinKey(sessionKey, backendID string) string {
	return sessionKey + "\x00" + backendID
}

// setBoundedPinLocked records key -> accountID with timestamp now. When
// inserting a new key at capacity, it first prunes expired entries and then
// evicts the oldest remaining entry if still at capacity.
func setBoundedPinLocked(pins map[string]sessionPin, key, accountID string, now time.Time) {
	if _, exists := pins[key]; !exists && len(pins) >= maxSessionPins {
		for k, p := range pins {
			if now.Sub(p.at) > sessionPinTTL {
				delete(pins, k)
			}
		}
		if len(pins) >= maxSessionPins {
			var oldestKey string
			var oldestAt time.Time
			for k, p := range pins {
				if oldestKey == "" || p.at.Before(oldestAt) {
					oldestKey = k
					oldestAt = p.at
				}
			}
			if oldestKey != "" {
				delete(pins, oldestKey)
			}
		}
	}
	pins[key] = sessionPin{accountID: accountID, at: now}
}

func getBoundedPinLocked(pins map[string]sessionPin, key string, now time.Time) (string, bool) {
	p, ok := pins[key]
	if !ok || now.Sub(p.at) > sessionPinTTL {
		return "", false
	}
	return p.accountID, true
}

// PinSession records that sessionKey's conversation ran on accountID, so later
// requests in it stay on that account. Empty session keys are ignored.
func (m *Manager) PinSession(sessionKey, accountID string) {
	if sessionKey == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[accountID]
	if !ok {
		return
	}
	setBoundedPinLocked(m.sessionPins, sessionPinKey(sessionKey, a.Backend), accountID, m.now())
}

// pinnedLocked returns the candidate account sessionKey's conversation last
// succeeded on, or "" for a new conversation.
func (m *Manager) pinnedLocked(sessionKey string, candidateIDs []string, now time.Time) string {
	if sessionKey == "" {
		return ""
	}
	seen := make(map[string]bool, 1)
	for _, id := range candidateIDs {
		a, ok := m.accounts[id]
		if !ok || seen[a.Backend] {
			continue
		}
		seen[a.Backend] = true
		p, ok := m.sessionPins[sessionPinKey(sessionKey, a.Backend)]
		if !ok || now.Sub(p.at) > sessionPinTTL {
			continue
		}
		if slices.Contains(candidateIDs, p.accountID) {
			return p.accountID
		}
	}
	return ""
}

// PinnedAccountName returns the "backend/name" label of the candidate account
// currently pinned for sessionKey, or "" if none is pinned.
func (m *Manager) PinnedAccountName(sessionKey string, candidateIDs []string) string {
	if sessionKey == "" {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pinnedID := m.pinnedLocked(sessionKey, candidateIDs, m.now())
	if pinnedID == "" {
		return ""
	}
	if a, ok := m.accounts[pinnedID]; ok {
		return a.Backend + "/" + a.Name
	}
	return pinnedID
}

// quotaBlockLocked reports whether the account is out of quota for the request
// (live quota used up, or a rate-limit cooldown) and when that ends.
func (m *Manager) quotaBlockLocked(id string, req SelectRequest, now time.Time) (bool, time.Time) {
	if until, ok := req.QuotaExhausted[id]; ok {
		return true, until
	}
	st := m.states[id]
	if st == nil {
		return false, time.Time{}
	}
	if now.Before(st.cooldownUntil) {
		return true, st.cooldownUntil
	}
	if until := st.groupCooldowns[req.QuotaGroup]; req.QuotaGroup != "" && now.Before(until) {
		return true, until
	}
	return false, time.Time{}
}

func sessionWaitError(name string, until, now time.Time) error {
	be := &backend.BackendError{
		Kind:       backend.ErrKindRateLimit,
		StatusCode: 429,
		Cause:      ErrSessionWaitForReset,
	}
	when := "its quota resets"
	if !until.IsZero() {
		when = "it resets in " + quota.FormatResetIn(&until, now)
		be.RetryAfter = max(int(until.Sub(now).Seconds()), 1)
	}
	be.Message = fmt.Sprintf("%s has no quota left for this model; this conversation stays on that account until %s (unset [sessions] wait_for_reset_when_exhausted to switch accounts instead)", name, when)
	return be
}

type Lease struct {
	Account     config.AccountConfig
	PrevAccount string // "backend/name" of the previously pinned session account when switched
	release     func()
}

func (l *Lease) Release() {
	if l != nil && l.release != nil {
		l.release()
		l.release = nil
	}
}

// prepareSelect captures the current clock and runs the optional enricher
// without holding m.mu so callers can read external state safely.
func (m *Manager) prepareSelect(req SelectRequest) (SelectRequest, time.Time) {
	m.mu.Lock()
	now := m.now()
	enrich := m.selectEnricher
	m.mu.Unlock()

	if req.QuotaGroup == "" && req.Backend != "" {
		req.QuotaGroup = quota.GroupForModel(req.Backend, req.UpstreamModel)
	}
	if enrich != nil {
		enrich(&req, now)
	}
	return req, now
}

type selectionOutcome struct {
	strategy      string
	pinnedID      string
	chosen        *config.AccountConfig
	eligible      []*config.AccountConfig
	usedPinned    bool
	allExhausted  bool
	chosenResetAt time.Time
	err           error
}

// selectLocked is the single selection path shared by Acquire, Preview, and
// Explain. When mutate is false, no routing cursors or sticky entries change.
func (m *Manager) selectLocked(req SelectRequest, now time.Time, mutate bool, note func(id, status, reason string)) selectionOutcome {
	strategy := normalizeStrategy(req.Strategy)
	out := selectionOutcome{strategy: strategy}

	if err := m.optInCheckLocked(strategy, req); err != nil {
		out.err = err
		return out
	}

	pinnedID := m.pinnedLocked(req.SessionKey, req.CandidateIDs, now)
	out.pinnedID = pinnedID
	if pinnedID != "" && req.WaitForResetWhenExhausted {
		if blocked, until := m.quotaBlockLocked(pinnedID, req, now); blocked {
			name := pinnedID
			if a, ok := m.accounts[pinnedID]; ok {
				name = a.Backend + "/" + a.Name
			}
			out.err = sessionWaitError(name, until, now)
			if note != nil {
				_, _ = m.eligibleLocked(req, pinnedID, now, note)
			}
			return out
		}
	}

	eligible, err := m.eligibleLocked(req, pinnedID, now, note)
	if err != nil {
		out.err = err
		return out
	}
	out.eligible = eligible

	allExhausted := true
	for _, a := range eligible {
		if _, exhausted := req.QuotaExhausted[a.ID]; !exhausted {
			allExhausted = false
			break
		}
	}
	out.allExhausted = allExhausted

	if pinnedID != "" && strategy != config.StrategyManual {
		for _, a := range eligible {
			if a.ID == pinnedID {
				out.chosen = a
				out.usedPinned = true
				break
			}
		}
	}

	if out.chosen != nil {
		// An existing conversation stays on its account to keep its context.
		if mutate && req.SessionKey != "" && (strategy == config.StrategySticky || strategy == config.StrategyRoundRobin) {
			setBoundedPinLocked(m.stickyMap, req.SessionKey, out.chosen.ID, now)
		}
		return out
	}

	out.chosen, out.chosenResetAt = m.pickLocked(strategy, req, eligible, now, mutate)
	return out
}

// Acquire picks an eligible account according to the strategy and reserves one concurrency slot.
// Default strategy is primary-first failover. round-robin and least-busy work freely for API-key
// accounts, and require explicit SubscriptionWarningAcked opt-in when subscription (ACP/CLI)
// accounts are in the candidate pool.
func (m *Manager) Acquire(req SelectRequest) (*Lease, error) {
	req, now := m.prepareSelect(req)
	m.mu.Lock()
	defer m.mu.Unlock()

	out := m.selectLocked(req, now, true, nil)
	if out.err != nil {
		return nil, out.err
	}
	chosen := out.chosen

	st := m.states[chosen.ID]
	st.inFlight++
	st.totalRequests++
	st.lastUsedAt = now
	st.requestTimestamps = append(st.requestTimestamps, now)

	acctCopy := *chosen
	prevAccount := ""
	if out.pinnedID != "" && out.pinnedID != chosen.ID {
		if pa, ok := m.accounts[out.pinnedID]; ok {
			prevAccount = pa.Backend + "/" + pa.Name
		} else {
			prevAccount = out.pinnedID
		}
	}
	id := chosen.ID
	released := false
	return &Lease{
		Account:     acctCopy,
		PrevAccount: prevAccount,
		release: func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if released {
				return
			}
			released = true
			if s, ok := m.states[id]; ok && s.inFlight > 0 {
				s.inFlight--
			}
		},
	}, nil
}

// Preview returns the account Acquire would pick for req, without counting a
// request or moving any routing state.
func (m *Manager) Preview(req SelectRequest) (config.AccountConfig, bool) {
	req, now := m.prepareSelect(req)
	m.mu.Lock()
	defer m.mu.Unlock()

	out := m.selectLocked(req, now, false, nil)
	if out.err != nil || out.chosen == nil {
		return config.AccountConfig{}, false
	}
	return *out.chosen, true
}

// optInCheckLocked enforces the explicit ban-risk opt-in for round-robin and
// least-busy when subscription accounts (agents, or an API key on a flat-rate
// plan) are candidates.
func (m *Manager) optInCheckLocked(strategy string, req SelectRequest) error {
	if strategy != config.StrategyRoundRobin && strategy != config.StrategyLeastBusy {
		return nil
	}
	for _, id := range req.CandidateIDs {
		if a, ok := m.accounts[id]; ok && descriptors.IsSubscription(*a) {
			if !req.SubscriptionWarningAcked {
				return ErrStrategyOptInNeeded
			}
			return nil
		}
	}
	return nil
}

func normalizeStrategy(strategy string) string {
	switch strategy {
	case config.StrategyFailover, config.StrategySticky, config.StrategyManual, config.StrategyRoundRobin, config.StrategyLeastBusy, config.StrategyMostQuota, config.StrategyFastest:
		return strategy
	default:
		return config.StrategyFailover
	}
}

// eligibleLocked returns the candidates a request may use, in priority order.
// When note is non-nil it is called with each candidate's status and reason.
func (m *Manager) eligibleLocked(req SelectRequest, pinnedID string, now time.Time, note func(id, status, reason string)) ([]*config.AccountConfig, error) {
	if note == nil {
		note = func(string, string, string) {}
	}
	eligible := make([]*config.AccountConfig, 0, len(req.CandidateIDs))
	var exhausted []*config.AccountConfig
	var reasons []string
	var limited *LimitBlock // the usage limit that ends soonest
	for _, id := range req.CandidateIDs {
		if req.ExcludeIDs != nil && req.ExcludeIDs[id] {
			note(id, "skipped", "already tried")
			continue
		}
		a, ok := m.accounts[id]
		if !ok {
			note(id, "skipped", "unknown account")
			continue
		}
		if req.BudgetExceededIDs != nil && req.BudgetExceededIDs[id] {
			reasons = append(reasons, fmt.Sprintf("%s (USD budget exceeded)", a.Name))
			note(id, "skipped", "USD budget exceeded")
			continue
		}
		if b, ok := req.LimitReached[id]; ok {
			if limited == nil || b.Until.Before(limited.Until) {
				limited = &b
			}
			reasons = append(reasons, fmt.Sprintf("%s (%s)", a.Name, b.Reason))
			note(id, "skipped", b.Reason)
			continue
		}
		st := m.states[id]
		if okElig, reason := m.isEligibleLocked(a, st, req.QuotaGroup, req.UpstreamModel, now); okElig {
			if until, out := req.QuotaExhausted[id]; out {
				exhausted = append(exhausted, a)
				r := "no quota left for this model"
				if !until.IsZero() {
					r += ", resets in " + quota.FormatResetIn(&until, now)
				}
				note(id, "quota used up", r)
				continue
			}
			eligible = append(eligible, a)
			reason := ""
			if t, ok := resetPriorityTime(a, req.QuotaResetsAt, now); ok {
				reason = "resets in " + quota.FormatResetIn(&t, now)
			}
			note(id, "eligible", reason)
		} else {
			reasons = append(reasons, fmt.Sprintf("%s (%s)", a.Name, reason))
			note(id, "skipped", reason)
		}
	}

	// Quota data can be a few minutes stale, so when every usable account looks
	// used up, try them anyway and let the provider decide.
	if len(eligible) == 0 {
		eligible = exhausted
	}
	if len(eligible) == 0 {
		if limited != nil {
			return nil, usageLimitError(*limited, now)
		}
		if len(reasons) > 0 {
			return nil, fmt.Errorf("%w: %v", ErrNoAvailableAccount, reasons)
		}
		return nil, ErrNoAvailableAccount
	}

	// If a quota threshold is configured (e.g. 90%), prefer accounts below that threshold
	// while still falling back to all eligible accounts if every candidate is above it.
	if req.QuotaThresholdPct > 0 && len(req.QuotaUsedPct) > 0 {
		thresh := float64(req.QuotaThresholdPct)
		under := make([]*config.AccountConfig, 0, len(eligible))
		for _, a := range eligible {
			if used, ok := req.QuotaUsedPct[a.ID]; !ok || used < thresh || a.ID == pinnedID {
				under = append(under, a)
			}
		}
		if len(under) > 0 {
			eligible = under
		}
	}
	return eligible, nil
}

func resetPriorityTime(a *config.AccountConfig, resets map[string]time.Time, now time.Time) (time.Time, bool) {
	if a == nil || len(resets) == 0 || !descriptors.IsSubscription(*a) {
		return time.Time{}, false
	}
	t, ok := resets[a.ID]
	if !ok || t.IsZero() || !t.After(now) {
		return time.Time{}, false
	}
	return t, true
}

// prioritizeSoonestReset stably orders eligible accounts so subscription
// accounts whose quota resets soonest come first, preserving candidate order
// for ties and accounts without a known future reset.
func prioritizeSoonestReset(eligible []*config.AccountConfig, resets map[string]time.Time, now time.Time) {
	if len(eligible) < 2 || len(resets) == 0 {
		return
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		ti, oki := resetPriorityTime(eligible[i], resets, now)
		tj, okj := resetPriorityTime(eligible[j], resets, now)
		if oki && okj {
			return ti.Before(tj)
		}
		return oki && !okj
	})
}

// pickLocked chooses among eligible accounts by strategy. With commit false it
// only previews the choice and leaves round-robin and sticky state unchanged.
func (m *Manager) pickLocked(strategy string, req SelectRequest, eligible []*config.AccountConfig, now time.Time, commit bool) (*config.AccountConfig, time.Time) {
	if strategy != config.StrategyManual && strategy != config.StrategyRoundRobin {
		prioritizeSoonestReset(eligible, req.QuotaResetsAt, now)
	}
	var chosen *config.AccountConfig
	var chosenResetAt time.Time
	switch strategy {
	case config.StrategyManual:
		chosen = eligible[0]

	case config.StrategyFailover:
		chosen = eligible[0]
		if t, ok := resetPriorityTime(chosen, req.QuotaResetsAt, now); ok {
			chosenResetAt = t
		}

	case config.StrategyMostQuota:
		chosen = eligible[0]
		bestUsed := req.QuotaUsedPct[chosen.ID]
		for _, a := range eligible[1:] {
			u := req.QuotaUsedPct[a.ID]
			if u < bestUsed {
				chosen = a
				bestUsed = u
			}
		}

	case config.StrategyFastest:
		chosen = eligible[0]
		for _, a := range eligible[1:] {
			if m.states[a.ID].ewmaLatencyMs < m.states[chosen.ID].ewmaLatencyMs {
				chosen = a
			}
		}

	case config.StrategyRoundRobin:
		if req.SessionKey != "" {
			if pinnedID, ok := getBoundedPinLocked(m.stickyMap, req.SessionKey, now); ok {
				for _, a := range eligible {
					if a.ID == pinnedID {
						chosen = a
						break
					}
				}
			}
		}
		if chosen == nil {
			key := req.RuleKey
			idx := m.rrCursor[key] % len(eligible)
			chosen = eligible[idx]
			if commit {
				m.rrCursor[key] = idx + 1
			}
		}
		if commit && req.SessionKey != "" {
			setBoundedPinLocked(m.stickyMap, req.SessionKey, chosen.ID, now)
		}

	case config.StrategyLeastBusy:
		chosen = eligible[0]
		for _, a := range eligible[1:] {
			stA := m.states[a.ID]
			stC := m.states[chosen.ID]
			if stA.inFlight < stC.inFlight || (stA.inFlight == stC.inFlight && stA.lastUsedAt.Before(stC.lastUsedAt)) {
				chosen = a
			}
		}

	default: // StrategySticky (primary-first on new/fallback sessions, never LRU-alternating)
		if req.SessionKey != "" {
			if pinnedID, ok := getBoundedPinLocked(m.stickyMap, req.SessionKey, now); ok {
				for _, a := range eligible {
					if a.ID == pinnedID {
						chosen = a
						break
					}
				}
			}
		}
		if chosen == nil {
			chosen = eligible[0]
			if t, ok := resetPriorityTime(chosen, req.QuotaResetsAt, now); ok {
				chosenResetAt = t
			}
		}
		if commit && req.SessionKey != "" {
			setBoundedPinLocked(m.stickyMap, req.SessionKey, chosen.ID, now)
		}
	}
	return chosen, chosenResetAt
}

// RecordSuccess resets transient auth/429 counters and clears any stale auth/disable banner.
func (m *Manager) RecordSuccess(accountID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.states[accountID]; ok {
		st.consecutive429 = 0
		st.consecutive5xx = 0
		st.group429 = nil
		st.consecutiveAuthErr = 0
		st.loginNeeded = false
		st.autoDisabled = false
		// A pause still running keeps its explanation.
		if !m.now().Before(st.cooldownUntil) {
			st.banner = ""
		}
		st.lastError = ""
	}
}

// RecordLatency folds a request duration into the account's moving average,
// which StrategyFastest selects on. Non-positive durations are ignored.
func (m *Manager) RecordLatency(accountID string, durMs int64) {
	if durMs <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[accountID]
	if !ok {
		return
	}
	if st.ewmaLatencyMs == 0 {
		st.ewmaLatencyMs = float64(durMs)
		return
	}
	st.ewmaLatencyMs = latencyEWMAWeight*float64(durMs) + (1-latencyEWMAWeight)*st.ewmaLatencyMs
}

// later returns the later of two times, so a short cooldown never replaces a
// longer one.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// restrictedPause is how long the other agy accounts rest after one of them is
// restricted, since Google can link accounts used from one machine.
const restrictedPause = 24 * time.Hour

// pauseSiblingsLocked cools down the other subscription accounts of a's
// backend and reports whether there were any.
func (m *Manager) pauseSiblingsLocked(a *config.AccountConfig, now time.Time) bool {
	paused := false
	for id, other := range m.accounts {
		if id == a.ID || other.Backend != a.Backend || other.Kind == config.KindAPIKey || !other.Enabled {
			continue
		}
		st := m.states[id]
		st.cooldownUntil = later(st.cooldownUntil, now.Add(restrictedPause))
		st.banner = fmt.Sprintf("Paused for 24h because %s/%s was restricted. Check this account, then restart apx to resume sooner.", a.Backend, a.Name)
		paused = true
	}
	return paused
}

// RecordError updates account health after a failed request.
// Returns whether the gateway is allowed to fail over to another account.
func (m *Manager) RecordError(accountID string, err error, rule config.RoutingRule) (allowFailover bool) {
	return m.RecordErrorForGroup(accountID, "", err, rule)
}

// RecordErrorForGroup is RecordError for a request against one quota group: a
// rate limit then cools down only that group. Other error kinds affect the
// whole account.
func (m *Manager) RecordErrorForGroup(accountID, quotaGroup string, err error, rule config.RoutingRule) (allowFailover bool) {
	m.mu.Lock()
	now := m.now()
	a, okA := m.accounts[accountID]
	st, okS := m.states[accountID]
	if !okA || !okS {
		m.mu.Unlock()
		return false
	}

	// The caller giving up says nothing about the account.
	if errors.Is(err, context.Canceled) {
		m.mu.Unlock()
		return false
	}

	st.totalErrors++
	st.lastError = err.Error()

	var autoDisableReason string
	be, isBE := backend.AsBackendError(err)
	if !isBE {
		// Treat untyped network/process errors as transient.
		m.mu.Unlock()
		return rule.Strategy == config.StrategyFailover
	}

	switch be.Kind {
	case backend.ErrKindTransient:
		allowFailover = rule.Strategy == config.StrategyFailover
		st.consecutive5xx++
		// A provider that keeps failing is skipped briefly instead of being
		// tried first by every request.
		if a.Kind == config.KindAPIKey && st.consecutive5xx >= 3 {
			st.cooldownUntil = later(st.cooldownUntil, now.Add(30*time.Second))
		}

	case backend.ErrKindRateLimit:
		var count int
		if quotaGroup != "" {
			if st.group429 == nil {
				st.group429 = make(map[string]int)
			}
			st.group429[quotaGroup]++
			count = st.group429[quotaGroup]
		} else {
			st.consecutive429++
			count = st.consecutive429
		}
		cooldown := 60 * time.Second
		if be.RetryAfter > 0 {
			cooldown = time.Duration(be.RetryAfter) * time.Second
		} else {
			mult := 1 << min(count-1, 4)
			cooldown = min(time.Duration(mult)*60*time.Second, 10*time.Minute)
		}
		if quotaGroup != "" {
			if st.groupCooldowns == nil {
				st.groupCooldowns = make(map[string]time.Time)
			}
			st.groupCooldowns[quotaGroup] = later(st.groupCooldowns[quotaGroup], now.Add(cooldown))
		} else {
			st.cooldownUntil = later(st.cooldownUntil, now.Add(cooldown))
		}
		allowFailover = rule.AllowCrossAccountRetryOn429 && rule.Strategy != config.StrategyManual

	case backend.ErrKindAuth:
		st.consecutiveAuthErr++
		if a.Kind == config.KindAPIKey {
			// API-key providers (e.g. DeepSeek) can return transient 401s during
			// server/governor outages; back off temporarily instead of permanently
			// disabling the account so it recovers automatically once the server is back.
			mult := 1 << min(st.consecutiveAuthErr-1, 3)
			cooldown := min(time.Duration(mult)*2*time.Minute, 10*time.Minute)
			st.cooldownUntil = later(st.cooldownUntil, now.Add(cooldown))
			allowFailover = rule.Strategy != config.StrategyManual
		} else {
			st.loginNeeded = true
			if st.consecutiveAuthErr >= 2 {
				st.autoDisabled = true
				a.Enabled = false
				autoDisableReason = fmt.Sprintf("Signed out (%d). Sign in again.", be.StatusCode)
				st.banner = autoDisableReason
			}
			allowFailover = false
		}

	case backend.ErrKindRestricted:
		st.autoDisabled = true
		a.Enabled = false
		autoDisableReason = "Account restricted by provider. Stop using this account immediately to protect it."
		st.banner = autoDisableReason
		if a.Backend == "agy" && a.Kind != config.KindAPIKey && m.pauseSiblingsLocked(a, now) {
			autoDisableReason = "Account restricted by provider. Your other agy accounts are paused for 24h."
			st.banner = autoDisableReason
		}
		allowFailover = false

	default:
		allowFailover = false
	}

	hook := m.onAutoDisable
	m.mu.Unlock()

	if autoDisableReason != "" && hook != nil {
		hook(accountID, autoDisableReason)
	}
	return allowFailover
}

// ClearHealth resets cooldown, login-needed, and auto-disable flags (e.g. after re-login or manual re-enable).
func (m *Manager) ClearHealth(accountID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.states[accountID]; ok {
		st.cooldownUntil = time.Time{}
		st.groupCooldowns = nil
		st.group429 = nil
		st.consecutive429 = 0
		st.consecutive5xx = 0
		st.consecutiveAuthErr = 0
		st.loginNeeded = false
		st.autoDisabled = false
		st.banner = ""
		st.lastError = ""
	}
	if a, ok := m.accounts[accountID]; ok {
		a.Enabled = true
		a.DisabledReason = ""
	}
}

func (m *Manager) Snapshots() []AccountSnapshot {
	m.runLoginCheck(false)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	out := make([]AccountSnapshot, 0, len(m.accounts))
	for id, a := range m.accounts {
		st := m.states[id]
		hourCount, dayCount := m.pruneTimestampsLocked(st, now)
		snap := AccountSnapshot{
			ID:             a.ID,
			Name:           a.Name,
			Kind:           a.Kind,
			Backend:        a.Backend,
			Enabled:        a.Enabled && !st.autoDisabled,
			State:          m.stateLocked(a, st, now),
			InFlight:       st.inFlight,
			MaxConcurrency: a.MaxConcurrency,
			TotalRequests:  st.totalRequests,
			TotalErrors:    st.totalErrors,
			HourRequests:   hourCount,
			DayRequests:    dayCount,
			HourlyLimit:    a.HourlyLimit,
			DailyLimit:     a.DailyLimit,
			ActiveHours:    a.ActiveHours,
			LastError:      firstNonEmptyStr(st.loginIssue, st.lastError),
			AutoDisabled:   st.autoDisabled,
			Banner:         st.banner,
		}
		if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
			t := st.cooldownUntil
			snap.CooldownUntil = &t
		}
		if st.activeHours != nil && !st.activeHours.IsActive(now) {
			if next := st.activeHours.NextActiveAt(now); !next.IsZero() {
				t := next
				snap.NextActiveAt = &t
			}
		}
		if !st.lastUsedAt.IsZero() {
			t := st.lastUsedAt
			snap.LastUsedAt = &t
		}
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Backend != out[j].Backend {
			return out[i].Backend < out[j].Backend
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (m *Manager) Banners() []HealthBanner {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []HealthBanner
	for id, a := range m.accounts {
		st := m.states[id]
		if st.banner != "" {
			out = append(out, HealthBanner{
				AccountID:   a.ID,
				AccountName: a.Name,
				Severity:    "critical",
				Message:     st.banner,
				Time:        st.lastUsedAt,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// SetLoginCheck registers a check that names the accounts which cannot work as
// their own account (no login, or the same Google account as another), and
// applies it now. Such accounts show as needing a login and are not routed to.
func (m *Manager) SetLoginCheck(fn func([]config.AccountConfig) map[string]string) {
	m.mu.Lock()
	m.loginCheck = fn
	m.loginCheckGen++
	m.mu.Unlock()
	m.runLoginCheck(true)
}

// RefreshLogins re-runs the login check, for example after a sign-in.
func (m *Manager) RefreshLogins() {
	m.runLoginCheck(true)
}

// runLoginCheck executes m.loginCheck outside m.mu so profile/disk I/O never
// blocks concurrent Acquire, RecordSuccess, or RecordError calls.
func (m *Manager) runLoginCheck(force bool) {
	m.mu.Lock()
	fn := m.loginCheck
	nowFn := m.now
	if fn == nil || (!force && nowFn().Sub(m.lastLoginCheck) < loginRecheckEvery) {
		m.mu.Unlock()
		return
	}
	accts := make([]config.AccountConfig, 0, len(m.accounts))
	for _, a := range m.accounts {
		accts = append(accts, *a)
	}
	// Config order is what decides which of two duplicates keeps the account.
	sort.SliceStable(accts, func(i, j int) bool { return m.order[accts[i].ID] < m.order[accts[j].ID] })
	m.loginCheckGen++
	gen := m.loginCheckGen
	m.mu.Unlock()

	issues := fn(accts)
	checkedAt := nowFn()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loginCheck == nil || gen != m.loginCheckGen {
		return
	}
	m.lastLoginCheck = checkedAt
	for id, st := range m.states {
		prev := st.loginIssue
		st.loginIssue = issues[id]
		if prev != "" && st.loginIssue == "" {
			// The login is back: drop the 401s counted before it, so the account
			// is not judged on the old error, and have it probed again.
			st.loginNeeded = false
			st.consecutiveAuthErr = 0
			st.banner = ""
			st.lastError = ""
			if a := m.accounts[id]; a != nil && m.onLoginRestored != nil {
				// Hand over a copy taken under the lock, not a pointer into shared config.
				go m.onLoginRestored(*a)
			}
		}
	}
}

// loginRecheckEvery is how often the login check re-reads the profiles on its
// own, so a sign-in made in another process (or a token refresh) shows up.
const loginRecheckEvery = 5 * time.Second

// SetLoginRestoredHook registers a function called, in its own goroutine, when
// an account that needed a login has one again, with a copy of its config.
func (m *Manager) SetLoginRestoredHook(fn func(acct config.AccountConfig)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onLoginRestored = fn
}
