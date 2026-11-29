package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

// openCodeGoSource marks meters read from OpenCode Go. Routing uses them for
// paid models only: see windowsForModel.
const openCodeGoSource = "opencode-go-live"

type openCodeGoMeter struct {
	Percent  *float64   `json:"percent"`
	ResetsAt *time.Time `json:"resetsAt"`
}

type openCodeGoUsageResp struct {
	Usage struct {
		Rolling *openCodeGoMeter `json:"rolling"`
		Weekly  *openCodeGoMeter `json:"weekly"`
		Monthly *openCodeGoMeter `json:"monthly"`
	} `json:"usage"`
}

// fetchOpenCodeGoQuota reads GET /inference/go/v1/usage, which sits beside the
// preset's /inference/go/openai/v1 base URL.
func fetchOpenCodeGoQuota(ctx context.Context, acct config.AccountConfig, apiKey string) (AccountQuota, error) {
	base := strings.TrimRight(strings.TrimSpace(acct.BaseURL), "/")
	if base == "" {
		base = "https://opencode.ai/inference/go/openai/v1"
	}
	body, err := bearerGet(ctx, strings.TrimSuffix(base, "/openai/v1")+"/v1/usage", apiKey)
	if err != nil {
		return AccountQuota{}, err
	}
	return ParseOpenCodeGoUsage(body)
}

// ParseOpenCodeGoUsage parses the 5-hour, weekly and monthly meters. The
// monthly one is a group of its own, since an account has two main windows.
func ParseOpenCodeGoUsage(raw []byte) (AccountQuota, error) {
	var p openCodeGoUsageResp
	if err := json.Unmarshal(raw, &p); err != nil {
		return AccountQuota{}, err
	}
	window := func(label string, mins int, m *openCodeGoMeter) *Window {
		if m == nil || m.Percent == nil {
			return nil
		}
		used := math.Max(0, math.Min(100, *m.Percent))
		return &Window{Label: label, UsedPercent: used, LeftPercent: 100 - used, WindowMins: mins, ResetsAt: m.ResetsAt}
	}
	q := AccountQuota{
		Source:    openCodeGoSource,
		PlanType:  "go",
		Primary:   window("5h", 300, p.Usage.Rolling),
		Secondary: window("Weekly", 10080, p.Usage.Weekly),
	}
	monthly := window("Monthly", 43200, p.Usage.Monthly)
	if q.Primary == nil && q.Secondary == nil && monthly == nil {
		return AccountQuota{}, fmt.Errorf("no usage meters in the reply")
	}
	if monthly != nil {
		if q.Primary != nil || q.Secondary != nil {
			q.Groups = []QuotaGroup{{Primary: q.Primary, Secondary: q.Secondary}}
		}
		q.Groups = append(q.Groups, QuotaGroup{ID: "monthly", Name: "Monthly", Primary: monthly})
	}
	return q, nil
}
