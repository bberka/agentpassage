package pool

import "github.com/bberka/agentpassage/internal/quota"

// CandidateExplanation describes how one candidate account was judged.
type CandidateExplanation struct {
	AccountID    string   `json:"account_id"`
	Account      string   `json:"account"` // backend/name
	Status       string   `json:"status"`  // eligible, quota used up, skipped
	Reason       string   `json:"reason,omitempty"`
	QuotaUsedPct *float64 `json:"quota_used_pct,omitempty"`
}

// Explanation is a dry run of Acquire: which account a request would get, and why.
type Explanation struct {
	Strategy   string                 `json:"strategy"`
	QuotaGroup string                 `json:"quota_group,omitempty"`
	PinnedTo   string                 `json:"pinned_to,omitempty"` // account the conversation is on
	Chosen     string                 `json:"chosen,omitempty"`    // backend/name
	ChosenID   string                 `json:"chosen_id,omitempty"`
	Why        string                 `json:"why,omitempty"`
	Error      string                 `json:"error,omitempty"`
	Candidates []CandidateExplanation `json:"candidates"`
}

// Explain runs the same selection as Acquire without reserving a slot or
// changing round-robin, sticky, or session state.
func (m *Manager) Explain(req SelectRequest) Explanation {
	req, now := m.prepareSelect(req)
	m.mu.Lock()
	defer m.mu.Unlock()

	strategy := normalizeStrategy(req.Strategy)
	ex := Explanation{Strategy: strategy, QuotaGroup: req.QuotaGroup}

	label := func(id string) string {
		if a, ok := m.accounts[id]; ok {
			return a.Backend + "/" + a.Name
		}
		return id
	}
	idx := make(map[string]int, len(req.CandidateIDs))
	for _, id := range req.CandidateIDs {
		c := CandidateExplanation{AccountID: id, Account: label(id)}
		if u, ok := req.QuotaUsedPct[id]; ok {
			c.QuotaUsedPct = &u
		}
		idx[id] = len(ex.Candidates)
		ex.Candidates = append(ex.Candidates, c)
	}
	note := func(id, status, reason string) {
		if i, ok := idx[id]; ok {
			ex.Candidates[i].Status = status
			ex.Candidates[i].Reason = reason
		}
	}

	out := m.selectLocked(req, now, false, note)
	if out.pinnedID != "" {
		ex.PinnedTo = label(out.pinnedID)
	}
	if out.err != nil {
		ex.Error = out.err.Error()
		return ex
	}

	ex.Chosen, ex.ChosenID = label(out.chosen.ID), out.chosen.ID
	switch {
	case out.usedPinned:
		ex.Why = "this conversation already runs on it"
	case out.allExhausted:
		ex.Why = "every account looks out of quota, so apx tries them anyway (quota data can be a few minutes old)"
	case len(out.eligible) == 1:
		ex.Why = "only eligible account"
	case !out.chosenResetAt.IsZero():
		ex.Why = "resets soonest (" + quota.FormatResetIn(&out.chosenResetAt, now) + ")"
	default:
		ex.Why = "picked by the " + out.strategy + " strategy"
	}
	return ex
}
