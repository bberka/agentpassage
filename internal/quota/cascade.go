package quota

import "strings"

// CascadeExhausted returns a copy of rep with shorter quota windows clamped to
// 0% left (100% used) whenever an enclosing longer window in the same scope is
// exhausted (0% left / >= 100% used). The input report and its window pointers
// are never mutated.
func CascadeExhausted(rep Report) Report {
	if len(rep.Accounts) == 0 {
		return rep
	}
	out := rep
	out.Accounts = make([]AccountQuota, len(rep.Accounts))
	for i, aq := range rep.Accounts {
		out.Accounts[i] = CascadeAccountExhausted(aq)
	}
	return out
}

// CascadeAccountExhausted returns a copy of q with shorter quota windows clamped
// to 0% left (100% used) whenever an enclosing longer window in the same scope
// is exhausted (0% left / >= 100% used).
//
// Scopes keep model-specific limits isolated: an exhausted account-wide Monthly
// window zeroes account-wide Weekly and 5h windows, and an exhausted account-wide
// Weekly window zeroes account-wide 5h, while a model-family or group window
// (such as agy Gemini, agy Claude & GPT, or Claude Fable) cascades only within
// that same group/family. Partial (non-zero remaining) windows never cascade.
func CascadeAccountExhausted(q AccountQuota) AccountQuota {
	maxExhausted := make(map[string]int)
	record := func(groupID string, w *Window) {
		if !isWindowExhausted(w) {
			return
		}
		dur := windowDurationMins(w)
		if dur <= 0 {
			return
		}
		scope := cascadeScope(groupID, w)
		if dur > maxExhausted[scope] {
			maxExhausted[scope] = dur
		}
	}

	record("", q.Primary)
	record("", q.Secondary)
	for _, g := range q.Groups {
		record(g.ID, g.Primary)
		record(g.ID, g.Secondary)
	}
	if len(maxExhausted) == 0 {
		return q
	}

	clamp := func(groupID string, w *Window) *Window {
		if w == nil {
			return nil
		}
		dur := windowDurationMins(w)
		if dur <= 0 {
			return w
		}
		scope := cascadeScope(groupID, w)
		if maxExhausted[scope] <= dur {
			return w
		}
		cp := *w
		cp.UsedPercent = 100
		cp.LeftPercent = 0
		return &cp
	}

	out := q
	out.Primary = clamp("", q.Primary)
	out.Secondary = clamp("", q.Secondary)
	if len(q.Groups) > 0 {
		out.Groups = make([]QuotaGroup, len(q.Groups))
		for i, g := range q.Groups {
			g.Primary = clamp(g.ID, g.Primary)
			g.Secondary = clamp(g.ID, g.Secondary)
			out.Groups[i] = g
		}
	}
	return out
}

// isWindowExhausted reports whether w is at 0% remaining (>= 100% used).
func isWindowExhausted(w *Window) bool {
	if w == nil {
		return false
	}
	if w.UsedPercent >= 99.95 {
		return true
	}
	// Handle callers/tests that only populate LeftPercent: a zeroed UsedPercent
	// with LeftPercent <= 0 means 0% remaining.
	return w.UsedPercent == 0 && w.LeftPercent <= 0
}

// cascadeScope returns the isolation scope for a window: "" for account-wide
// windows, or a normalized group / model-family identifier for scoped windows.
func cascadeScope(groupID string, w *Window) string {
	id := strings.ToLower(strings.TrimSpace(groupID))
	if id != "" && !isTimeWindowGroupID(id) {
		return id
	}
	if w != nil {
		if fam := ModelFamily(w.Label); fam != "" {
			return fam
		}
	}
	return ""
}

// isTimeWindowGroupID reports whether a QuotaGroup ID names a time-window tier
// (like OpenCode Go's "monthly" group) rather than a model family.
func isTimeWindowGroupID(id string) bool {
	switch id {
	case "monthly", "weekly", "daily", "5h", "hourly", "session":
		return true
	default:
		return false
	}
}

// windowDurationMins returns the window duration in minutes, using WindowMins
// when set or inferring a canonical duration from Label. Returns 0 when unknown.
func windowDurationMins(w *Window) int {
	if w == nil {
		return 0
	}
	if w.WindowMins > 0 {
		return w.WindowMins
	}
	l := strings.ToLower(strings.TrimSpace(w.Label))
	switch {
	case strings.Contains(l, "month") || strings.Contains(l, "30d"):
		return 30 * 24 * 60
	case strings.Contains(l, "week") || strings.Contains(l, "7d"):
		return 7 * 24 * 60
	case strings.Contains(l, "daily") || strings.Contains(l, "24h") || strings.Contains(l, "day"):
		return 24 * 60
	case strings.Contains(l, "5h") || strings.Contains(l, "session"):
		return 5 * 60
	case strings.Contains(l, "1h") || strings.Contains(l, "hour"):
		return 60
	case ModelFamily(l) != "":
		// Model-family windows without an explicit duration (e.g. Claude Fable)
		// are weekly limits.
		return 7 * 24 * 60
	default:
		return 0
	}
}
