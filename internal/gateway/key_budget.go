package gateway

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
)

// keyBudgetBlock reports the spend cap a client key has reached and when it
// frees again. Caps count the calendar day and month in the server's time
// zone. When both are reached it names the monthly one, which frees later.
func (s *Server) keyBudgetBlock(k *config.ClientKey, now time.Time) (string, time.Time, bool) {
	if s.usage == nil || (k.DailyBudgetUSD <= 0 && k.MonthlyBudgetUSD <= 0) {
		return "", time.Time{}, false
	}
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	day, month := s.usage.KeySpend(k.ID, k.Name, dayStart, monthStart)
	if k.MonthlyBudgetUSD > 0 && month >= k.MonthlyBudgetUSD {
		return "monthly", monthStart.AddDate(0, 1, 0), true
	}
	if k.DailyBudgetUSD > 0 && day >= k.DailyBudgetUSD {
		return "daily", dayStart.AddDate(0, 0, 1), true
	}
	return "", time.Time{}, false
}

// withKeyBudget refuses a client key that has reached a spend cap. It wraps
// the endpoints that send work to an account; listing models stays open.
func (s *Server) withKeyBudget(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principalFromContext(r.Context())
		if p == nil || p.Client == nil {
			next(w, r)
			return
		}
		now := s.now()
		period, resetsAt, blocked := s.keyBudgetBlock(p.Client, now)
		if !blocked {
			next(w, r)
			return
		}
		limit := p.Client.DailyBudgetUSD
		if period == "monthly" {
			limit = p.Client.MonthlyBudgetUSD
		}
		msg := fmt.Sprintf("API key %q reached its %s spend cap of $%.2f. It resets in %s.",
			p.KeyName, period, limit, quota.FormatResetIn(&resetsAt, now))
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(resetsAt.Sub(now).Seconds()))))
		if r.URL.Path == "/v1/messages" {
			writeAnthropicError(w, http.StatusTooManyRequests, "rate_limit_error", msg)
			return
		}
		writeOpenAIError(w, http.StatusTooManyRequests, "insufficient_quota", msg)
	}
}
