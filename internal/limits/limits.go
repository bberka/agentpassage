// Package limits rations a provider's weekly, monthly and balance limits over
// days: at most so much of them may be used in each period. Pace mode instead
// spreads whatever is left of a window evenly over the days until it resets.
//
// It counts the change between the readings providers report, so it is only as
// exact as those, and use outside apx counts too.
package limits

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
)

// MaxDays is the longest period.
const MaxDays = 30

// Rules are the allowances of one account per period. Zero means no limit.
// Pace replaces the weekly and monthly allowances with an even share of what
// remains until that window resets; the numbers stay as the fallback.
// APXOnly counts only provider quota changes observed after requests sent
// through this apx instance, ignoring usage from other machines or tools.
type Rules struct {
	Days    int
	Weekly  float64 // percentage points of the whole window
	Monthly float64
	Balance float64 // in the balance's currency
	Pace    bool
	APXOnly bool
}

// ParseDays reads a period such as "1d" or "3d".
func ParseDays(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(s), "d"))
	if err != nil || n < 1 || n > MaxDays {
		return 0, fmt.Errorf("period must be 1d to %dd", MaxDays)
	}
	return n, nil
}

// For returns acct's rules: the default ones, with the values the account sets
// replacing them. A negative account value removes that limit.
func For(cfg *config.Config, acct config.AccountConfig) Rules {
	merged := cfg.Limits
	if own := acct.Limits; own != nil {
		pick := func(dst *float64, v float64) {
			if v != 0 {
				*dst = v
			}
		}
		pick(&merged.Weekly, own.Weekly)
		pick(&merged.Monthly, own.Monthly)
		pick(&merged.Balance, own.Balance)
		if own.Every != "" {
			merged.Every = own.Every
		}
	}
	every := merged.Every
	pace := strings.EqualFold(strings.TrimSpace(every), "pace")
	if pace {
		every = "1d"
	}
	days, err := ParseDays(every)
	if err != nil {
		days = 1
	}
	apxOnly := cfg.Limits.APXOnly != nil && *cfg.Limits.APXOnly
	if acct.Limits != nil && acct.Limits.APXOnly != nil {
		apxOnly = *acct.Limits.APXOnly
	}
	return Rules{Days: days, Weekly: max(merged.Weekly, 0), Monthly: max(merged.Monthly, 0), Balance: max(merged.Balance, 0), Pace: pace, APXOnly: apxOnly}
}

func (r Rules) allowance(class string) float64 {
	switch class {
	case quota.ClassWeekly:
		return r.Weekly
	case quota.ClassMonthly:
		return r.Monthly
	}
	return r.Balance
}

// entry is what apx remembers about one limit of one account.
type entry struct {
	Account      string    `json:"account"`
	Class        string    `json:"class"`
	Scope        string    `json:"scope,omitempty"`
	Label        string    `json:"label"`
	Start        time.Time `json:"start"` // local midnight the period began
	Spent        float64   `json:"spent"`
	Extra        float64   `json:"extra,omitempty"`        // allowed on top in this period
	Last         float64   `json:"last"`                   // newest reading
	WindowSpent  float64   `json:"window_spent,omitempty"` // use of the current provider window today
	WindowStart  time.Time `json:"window_start,omitzero"`  // local midnight of that day
	ResetsAt     time.Time `json:"resets_at,omitzero"`
	At           time.Time `json:"at"`            // when the newest reading was taken
	AttributedAt time.Time `json:"attributed_at"` // latest apx activity already credited to Spent
	Notified     bool      `json:"notified,omitempty"`
}

// Status is one limit that has an allowance.
type Status struct {
	AccountID string        `json:"account_id"`
	Class     string        `json:"class"`
	Scope     string        `json:"scope,omitempty"`
	Label     string        `json:"label"`
	Used      float64       `json:"used"`
	Allowed   float64       `json:"allowed"`
	Days      int           `json:"days"`
	EndsIn    time.Duration `json:"-"`
	Reached   bool          `json:"reached"`
	Paced     bool          `json:"paced,omitempty"`
	Note      string        `json:"note,omitempty"` // why pace fell back, when it did
	key       string
	grant     float64 // one allowance, before Extra
}

// Amount formats a quantity of this limit.
func (s Status) Amount(v float64) string {
	if s.Class == quota.ClassBalance {
		return fmt.Sprintf("%.2f %s", v, s.Label)
	}
	return fmt.Sprintf("%.0f%%", v)
}

// Name is the limit in plain words, such as "weekly" or "weekly Fable".
func (s Status) Name() string {
	name := s.Class
	if s.Class != quota.ClassBalance && !strings.EqualFold(s.Label, s.Class) {
		name += " " + s.Label
	}
	if s.Scope != "" {
		name += " " + s.Scope
	}
	return name
}

// Period is the period in plain words: "daily" or "3 day".
func (s Status) Period() string {
	if s.Days == 1 {
		return "daily"
	}
	return fmt.Sprintf("%d day", s.Days)
}

type modelActivity struct {
	inFlight int
	lastEnd  time.Time
}

// Tracker keeps the counts in limits.json, so a restart doesn't reset them.
type Tracker struct {
	mu          sync.Mutex
	path        string
	now         func() time.Time
	activity    map[string]map[string]*modelActivity // accountID -> upstreamModel -> activity
	cached      map[string]*entry
	cachedMod   time.Time
	cachedSize  int64
	cachedValid bool
}

func New(dataDir string) *Tracker {
	return &Tracker{
		path:     filepath.Join(dataDir, "limits.json"),
		now:      time.Now,
		activity: make(map[string]map[string]*modelActivity),
	}
}

// BeginActivity records that this apx instance started a request on accountID
// for upstreamModel and returns a function to call when it finishes.
func (t *Tracker) BeginActivity(accountID, upstreamModel string) func() {
	if t == nil || accountID == "" {
		return func() {}
	}
	t.mu.Lock()
	byModel := t.activity[accountID]
	if byModel == nil {
		byModel = make(map[string]*modelActivity)
		t.activity[accountID] = byModel
	}
	act := byModel[upstreamModel]
	if act == nil {
		act = &modelActivity{}
		byModel[upstreamModel] = act
	}
	act.inFlight++
	t.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if act.inFlight > 0 {
				act.inFlight--
			}
			now := t.now()
			if now.After(act.lastEnd) {
				act.lastEnd = now
			}
		})
	}
}

// RecordActivity records a completed apx request on accountID for upstreamModel at at.
func (t *Tracker) RecordActivity(accountID, upstreamModel string, at time.Time) {
	if t == nil || accountID == "" || at.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	byModel := t.activity[accountID]
	if byModel == nil {
		byModel = make(map[string]*modelActivity)
		t.activity[accountID] = byModel
	}
	act := byModel[upstreamModel]
	if act == nil {
		act = &modelActivity{}
		byModel[upstreamModel] = act
	}
	if at.After(act.lastEnd) {
		act.lastEnd = at
	}
}

// attributionLag is how long after a completed apx request a delayed provider
// quota reading may still be attributed to it when no gain was seen yet.
const attributionLag = 2 * time.Minute

func (t *Tracker) activeForLimitLocked(acct *config.AccountConfig, e *entry, checkedAt time.Time) (active bool, latestAct time.Time, inFlight bool) {
	for model, act := range t.activity[acct.ID] {
		if model != "" && !quota.Meters(acct.Backend, e.Scope, e.Label, model) {
			continue
		}
		if act.inFlight > 0 {
			active = true
			inFlight = true
			continue
		}
		if act.lastEnd.IsZero() || !act.lastEnd.After(e.AttributedAt) {
			continue
		}
		betweenPolls := act.lastEnd.After(e.At) && !act.lastEnd.After(checkedAt.Add(time.Second))
		withinLag := !act.lastEnd.After(e.At) && checkedAt.Sub(act.lastEnd) <= attributionLag
		if betweenPolls || withinLag {
			active = true
			if act.lastEnd.After(latestAct) {
				latestAct = act.lastEnd
			}
		}
	}
	return active, latestAct, inFlight
}

func cloneEntries(src map[string]*entry) map[string]*entry {
	dst := make(map[string]*entry, len(src))
	for k, e := range src {
		if e != nil {
			cp := *e
			dst[k] = &cp
		}
	}
	return dst
}

func (t *Tracker) load() (map[string]*entry, error) {
	info, err := os.Stat(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		t.cached = map[string]*entry{}
		t.cachedMod = time.Time{}
		t.cachedSize = 0
		t.cachedValid = true
		return map[string]*entry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", t.path, err)
	}
	if t.cachedValid && info.ModTime().Equal(t.cachedMod) && info.Size() == t.cachedSize {
		return cloneEntries(t.cached), nil
	}
	entries := map[string]*entry{}
	data, err := os.ReadFile(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		t.cached = map[string]*entry{}
		t.cachedMod = time.Time{}
		t.cachedSize = 0
		t.cachedValid = true
		return map[string]*entry{}, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &entries)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", t.path, err)
	}
	t.cached = cloneEntries(entries)
	t.cachedMod = info.ModTime()
	t.cachedSize = info.Size()
	t.cachedValid = true
	return entries, nil
}

func (t *Tracker) save(entries map[string]*entry) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(t.path), "limits-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), t.path); err != nil {
		return err
	}
	if info, statErr := os.Stat(t.path); statErr == nil {
		t.cached = cloneEntries(entries)
		t.cachedMod = info.ModTime()
		t.cachedSize = info.Size()
		t.cachedValid = true
	} else {
		t.cachedValid = false
	}
	return nil
}

func midnight(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// roll starts a new period when e's one is over.
func (e *entry) roll(days int, now time.Time) bool {
	if now.Before(e.Start.AddDate(0, 0, days)) {
		return false
	}
	e.Start, e.Spent, e.Extra, e.Notified = midnight(now), 0, 0, false
	return true
}

// preparePace fills the per-day window counter on an entry saved before pace
// existed. Spend from an earlier day is not today's.
func (e *entry) preparePace(now time.Time) {
	if !e.WindowStart.IsZero() {
		return
	}
	e.WindowStart = e.Start
	if midnight(now).Equal(midnight(e.Start)) {
		e.WindowSpent = e.Spent
	}
}

// rollPace starts a new day for the current provider window.
func (e *entry) rollPace(now time.Time) {
	if e.WindowStart.IsZero() || now.Before(e.WindowStart.AddDate(0, 0, 1)) {
		return
	}
	e.WindowStart, e.WindowSpent = midnight(now), 0
}

// lateStart is how old the previous reading may be for the change since it to
// still count in a period that began after it.
const lateStart = 15 * time.Minute

// add counts the change from the previous reading to l. When countSpend is
// false (apx_only mode with no apx activity), it advances the baseline reading
// without adding external usage to Spent.
func (e *entry) add(l quota.LongLimit, at time.Time, countSpend bool) bool {
	switch {
	case e.Class == quota.ClassBalance:
		// A top-up raises the balance and is not negative spending.
		gain := max(e.Last-l.Value, 0)
		e.Last = l.Value
		if countSpend && gain > 0 {
			e.Spent += gain
			return true
		}
		return false
	// The window reset: everything used since then is new. Providers may report
	// the old reset time for a while, so a clear drop counts as one too.
	case !e.ResetsAt.IsZero() && !at.Before(e.ResetsAt) && l.ResetsAt.After(e.ResetsAt.Add(time.Hour)),
		l.Value < e.Last-0.5 && (e.ResetsAt.IsZero() || l.ResetsAt.After(e.ResetsAt.Add(time.Hour))):
		e.Last = l.Value
		if !countSpend {
			e.WindowSpent = 0
			return false
		}
		// The new window's use replaces today's, so the old window can't use up the new share.
		e.Spent += l.Value
		e.WindowSpent = l.Value
		return l.Value > 0
	// Without a reset a small drop is noise, so the highest reading stays.
	case l.Value > e.Last:
		gain := l.Value - e.Last
		e.Last = l.Value
		if countSpend {
			e.Spent += gain
			e.WindowSpent += gain
			return true
		}
		return false
	}
	return false
}

// paceShare is today's even share of what remains of a window until resets.
// A day is 24h, rounded up, and less than one day means the rest of it.
// ok is false when the reset time is missing or already past.
func paceShare(usedPercent, spentToday float64, resets, now time.Time) (share float64, days int, ok bool) {
	if resets.IsZero() || !resets.After(now) {
		return 0, 0, false
	}
	day := 24 * time.Hour
	days = max(int((resets.Sub(now)+day-1)/day), 1)
	start := min(max(100-usedPercent, 0)+max(spentToday, 0), 100)
	return start / float64(days), days, true
}

// Observe counts the readings in rep that are newer than the ones seen before.
func (t *Tracker) Observe(cfg *config.Config, rep quota.Report, now time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries, err := t.load()
	if err != nil {
		return err
	}
	changed := false
	for _, q := range rep.Accounts {
		acct := cfg.FindAccount(q.AccountID)
		if acct == nil || q.CheckedAt.IsZero() {
			continue
		}
		rules := For(cfg, *acct)
		for _, l := range q.LongLimits() {
			key := strings.Join([]string{q.AccountID, l.Class, l.Scope, l.Label}, "|")
			e := entries[key]
			if e == nil {
				entries[key] = &entry{Account: q.AccountID, Class: l.Class, Scope: l.Scope, Label: l.Label,
					Start: midnight(now), Last: l.Value, WindowStart: midnight(now), ResetsAt: l.ResetsAt, At: q.CheckedAt}
				changed = true
				continue
			}
			if !q.CheckedAt.After(e.At) {
				continue
			}
			e.preparePace(now)
			if e.roll(rules.Days, now) && e.At.Before(e.Start.Add(-lateStart)) {
				// Use between an old reading and this period isn't counted in it.
				e.Last = l.Value
			}
			e.rollPace(now)
			if rules.APXOnly {
				active, latestAct, inFlight := t.activeForLimitLocked(acct, e, q.CheckedAt)
				if gained := e.add(l, q.CheckedAt, active); gained && !inFlight && latestAct.After(e.AttributedAt) {
					e.AttributedAt = latestAct
				}
			} else {
				e.add(l, q.CheckedAt, true)
			}
			e.ResetsAt, e.At = l.ResetsAt, q.CheckedAt
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return t.save(entries)
}

func statuses(cfg *config.Config, entries map[string]*entry, now time.Time) []Status {
	var out []Status
	for key, e := range entries {
		acct := cfg.FindAccount(e.Account)
		if acct == nil {
			continue
		}
		rules := For(cfg, *acct)
		cur := *e
		cur.preparePace(now)
		cur.roll(rules.Days, now)
		cur.rollPace(now)
		used := cur.Spent
		allowance := rules.allowance(e.Class)
		paced, note := false, ""
		endsAt := cur.Start.AddDate(0, 0, rules.Days)
		if rules.Pace && e.Class != quota.ClassBalance {
			if share, days, ok := paceShare(cur.Last, cur.WindowSpent, cur.ResetsAt, now); ok {
				paced = true
				used = cur.WindowSpent
				allowance = share
				endsAt = cur.WindowStart.AddDate(0, 0, 1)
				if days == 1 {
					endsAt = cur.ResetsAt
				}
			} else if allowance > 0 {
				note = "reset time unknown, using the fixed limit"
			}
		}
		if allowance <= 0 {
			continue
		}
		s := Status{
			AccountID: e.Account, Class: e.Class, Scope: e.Scope, Label: e.Label,
			Used: math.Round(used*100) / 100, Allowed: math.Round((allowance+cur.Extra)*100) / 100,
			Days: rules.Days, EndsIn: endsAt.Sub(now), Reached: false,
			Paced: paced, Note: note, key: key, grant: allowance,
		}
		s.Reached = s.Used >= s.Allowed
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Status) int { return strings.Compare(a.key, b.key) })
	return out
}

// Statuses lists every limit that has an allowance, by account.
func (t *Tracker) Statuses(cfg *config.Config, now time.Time) ([]Status, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries, err := t.load()
	if err != nil {
		return nil, err
	}
	return statuses(cfg, entries, now), nil
}

// Announce returns the limits reached since the last call.
func (t *Tracker) Announce(cfg *config.Config, now time.Time) ([]Status, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries, err := t.load()
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, s := range statuses(cfg, entries, now) {
		e := entries[s.key]
		if s.Reached && !e.Notified {
			e.Notified = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, t.save(entries)
}

// Allow adds one more allowance, for this period only, to each of the account's
// limits that is reached. It returns how many it raised.
func (t *Tracker) Allow(cfg *config.Config, accountID string, now time.Time) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries, err := t.load()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, s := range statuses(cfg, entries, now) {
		if s.AccountID != accountID || !s.Reached {
			continue
		}
		e := entries[s.key]
		rules := For(cfg, *cfg.FindAccount(accountID))
		e.preparePace(now)
		e.roll(rules.Days, now)
		e.rollPace(now)
		basis := e.Spent
		if s.Paced {
			basis = e.WindowSpent
		}
		grant := s.grant
		if grant <= 0 {
			grant = rules.allowance(e.Class)
		}
		// A full allowance becomes free again, however far past it the use went.
		e.Extra = max(basis, s.Allowed) - s.Allowed + e.Extra + grant
		e.Notified = false
		n++
	}
	if n == 0 {
		return 0, nil
	}
	return n, t.save(entries)
}

// Blocking returns the reached limit that keeps the account from serving
// upstreamModel longest.
func Blocking(list []Status, accountID, backend, upstreamModel string) (Status, bool) {
	var out Status
	found := false
	for _, s := range list {
		if s.AccountID == accountID && s.Reached && quota.Meters(backend, s.Scope, s.Label, upstreamModel) && (!found || s.EndsIn > out.EndsIn) {
			out, found = s, true
		}
	}
	return out, found
}

// Fields are the settings of a LimitsConfig, in display order.
var Fields = []string{"every", quota.ClassWeekly, quota.ClassMonthly, quota.ClassBalance}

// Value returns a setting as text: "" when unset and "off" when removed.
func Value(c config.LimitsConfig, field string) string {
	switch field {
	case "every":
		return c.Every
	case "apx-only", "apx_only":
		if c.APXOnly == nil {
			return ""
		}
		if *c.APXOnly {
			return "on"
		}
		return "off"
	}
	v := *number(&c, field)
	switch {
	case v < 0:
		return "off"
	case v == 0:
		return ""
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func number(c *config.LimitsConfig, field string) *float64 {
	switch field {
	case quota.ClassWeekly:
		return &c.Weekly
	case quota.ClassMonthly:
		return &c.Monthly
	}
	return &c.Balance
}

// SetValue changes one setting from text. "" unsets it, which in an account
// means the default. "off" removes the limit.
func SetValue(c *config.LimitsConfig, field, text string, account bool) error {
	text = strings.TrimSuffix(strings.TrimSpace(text), "%")
	if field == "apx-only" || field == "apx_only" {
		switch strings.ToLower(text) {
		case "":
			c.APXOnly = nil
		case "on", "true", "1", "yes":
			v := true
			c.APXOnly = &v
		case "off", "false", "0", "no":
			if account {
				v := false
				c.APXOnly = &v
			} else {
				c.APXOnly = nil
			}
		default:
			return fmt.Errorf("apx-only must be on, off, or empty")
		}
		return nil
	}
	if field == "every" {
		if strings.EqualFold(text, "pace") {
			c.Every = "pace"
			return nil
		}
		if text != "" {
			days, err := ParseDays(text)
			if err != nil {
				return err
			}
			text = fmt.Sprintf("%dd", days)
		}
		c.Every = text
		return nil
	}
	var v float64
	switch {
	case text == "off":
		if account {
			v = -1
		}
	case text != "":
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || !(n > 0) || math.IsInf(n, 1) || (field != quota.ClassBalance && n > 100) {
			if field == quota.ClassBalance {
				return fmt.Errorf("balance must be an amount above 0, or off")
			}
			return fmt.Errorf("%s must be a percentage from 1 to 100, or off", field)
		}
		v = n
	}
	*number(c, field) = v
	return nil
}

// Describe lists, in one line each, how much of every limit of an account is
// used. An account with rules but nothing to count them against says so.
func Describe(cfg *config.Config, acct config.AccountConfig, list []Status) []string {
	rules := For(cfg, acct)
	var out []string
	for _, s := range list {
		if s.AccountID != acct.ID {
			continue
		}
		line := fmt.Sprintf("%s: %s of %s used (%s), %s left", s.Name(), s.Amount(s.Used), s.Amount(s.Allowed), s.Period(), quota.FormatResetIn(ptr(time.Now().Add(s.EndsIn)), time.Now()))
		if s.Note != "" {
			line += ", " + s.Note
		} else if s.Paced {
			line += ", paced"
		}
		if rules.APXOnly {
			line += ", apx only"
		}
		if s.Reached {
			line += ", reached"
		}
		out = append(out, line)
	}
	if len(out) == 0 && rules.Weekly+rules.Monthly+rules.Balance > 0 {
		out = append(out, "not limited: no matching limit reported by the provider yet")
	}
	return out
}

func ptr[T any](v T) *T { return &v }
