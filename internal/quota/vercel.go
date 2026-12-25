package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

type vercelCreditsResp struct {
	Balance   json.RawMessage `json:"balance"`
	TotalUsed json.RawMessage `json:"total_used"`
}

func parseJSONFloat(raw json.RawMessage) (float64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var unquoted string
		if err := json.Unmarshal(raw, &unquoted); err != nil {
			return 0, false
		}
		s = strings.TrimSpace(unquoted)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// fetchVercelQuota reads GET /v1/credits for Vercel AI Gateway / Token Pass
// accounts. Token Pass-scoped API keys cannot read team credits and receive
// HTTP 403, in which case quota falls back cleanly to local tracking.
func fetchVercelQuota(ctx context.Context, acct config.AccountConfig, apiKey string) (AccountQuota, error) {
	if strings.TrimSpace(apiKey) == "" {
		return AccountQuota{}, fmt.Errorf("missing API key")
	}
	base := strings.TrimRight(strings.TrimSpace(acct.BaseURL), "/")
	if base == "" {
		base = "https://ai-gateway.vercel.sh/v1"
	}
	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(qctx, http.MethodGet, base+"/credits", nil)
	if err != nil {
		return AccountQuota{}, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return AccountQuota{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusForbidden {
		return AccountQuota{Source: "local-tracked", PlanType: "token-pass"}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AccountQuota{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return ParseVercelCredits(body)
}

// ParseVercelCredits parses GET /v1/credits JSON into an AccountQuota.
func ParseVercelCredits(raw []byte) (AccountQuota, error) {
	var p vercelCreditsResp
	if err := json.Unmarshal(raw, &p); err != nil {
		return AccountQuota{}, err
	}
	bal, hasBal := parseJSONFloat(p.Balance)
	used, hasUsed := parseJSONFloat(p.TotalUsed)
	if !hasBal && !hasUsed {
		return AccountQuota{}, fmt.Errorf("no credit fields in the reply")
	}
	q := AccountQuota{
		Source:   "vercel-live",
		PlanType: "token-pass",
	}
	if hasBal {
		q.Balances = []Balance{{Currency: "USD", Amount: bal}}
		if hasUsed {
			q.Credits = fmt.Sprintf("bal: $%.2f · used: $%.2f", bal, used)
		} else {
			q.Credits = fmt.Sprintf("bal: $%.2f", bal)
		}
	} else {
		q.Credits = fmt.Sprintf("used: $%.2f", used)
	}
	return q, nil
}
