package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

// On Windows agy.exe takes its login from the shared Credential Manager entry
// whatever profile it is pointed at, so `agy /usage` reports the host session
// for every account. Instead, read the profile's own access token and ask
// Google's quota endpoint directly.

// agyQuotaURL is the endpoint agy itself calls; tests replace it.
var agyQuotaURL = "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuota"

type agyTokenFile struct {
	Token struct {
		AccessToken string `json:"access_token"`
		Expiry      string `json:"expiry"`
	} `json:"token"`
}

func agyTokenPath(pdir string) string {
	return filepath.Join(pdir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

// agyProfileSignedIn reports whether the profile holds its own agy login.
func agyProfileSignedIn(pdir string) bool {
	fi, err := os.Stat(agyTokenPath(pdir))
	return err == nil && fi.Size() > 0
}

// fetchAgyQuotaDirect reads the quota of the account whose login lives in pdir.
// The endpoint reports the 5-hour limit only; the weekly limit is not exposed.
func fetchAgyQuotaDirect(ctx context.Context, acct config.AccountConfig, pdir string, now time.Time) (AccountQuota, error) {
	raw, err := os.ReadFile(agyTokenPath(pdir))
	if err != nil {
		return AccountQuota{}, fmt.Errorf("agy account %q is not signed in", acct.Name)
	}
	var tf agyTokenFile
	if err := json.Unmarshal(raw, &tf); err != nil || tf.Token.AccessToken == "" {
		return AccountQuota{}, fmt.Errorf("agy account %q is not signed in", acct.Name)
	}
	if exp, err := time.Parse(time.RFC3339Nano, tf.Token.Expiry); err == nil && !exp.After(now) {
		return AccountQuota{}, fmt.Errorf("agy account %q login expired; use the account once to renew it", acct.Name)
	}

	qctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(qctx, http.MethodPost, agyQuotaURL, strings.NewReader(`{"project":"default-cli-project"}`))
	if err != nil {
		return AccountQuota{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tf.Token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "antigravity")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return AccountQuota{}, fmt.Errorf("agy quota request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return AccountQuota{}, fmt.Errorf("agy account %q login expired; use the account once to renew it", acct.Name)
	case resp.StatusCode != http.StatusOK:
		return AccountQuota{}, fmt.Errorf("agy quota request: HTTP %d", resp.StatusCode)
	}
	return parseAgyQuotaBuckets(body, now)
}

// parseAgyQuotaBuckets turns retrieveUserQuota buckets into per-family groups.
// Models of one family share a limit, so the lowest remaining fraction wins.
func parseAgyQuotaBuckets(body []byte, now time.Time) (AccountQuota, error) {
	var env struct {
		Buckets []struct {
			ModelID           string   `json:"modelId"`
			RemainingFraction *float64 `json:"remainingFraction"`
			ResetTime         string   `json:"resetTime"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return AccountQuota{}, fmt.Errorf("agy quota response: %w", err)
	}
	type fam struct {
		left  float64
		reset string
	}
	fams := map[string]*fam{}
	var order []string
	for _, b := range env.Buckets {
		if b.RemainingFraction == nil || b.ResetTime == "" {
			continue // tab-completion models carry no limit
		}
		name := "Gemini"
		if id := strings.ToLower(b.ModelID); strings.Contains(id, "claude") || strings.Contains(id, "gpt") {
			name = "Claude and GPT models"
		}
		f, ok := fams[name]
		if !ok {
			f = &fam{left: *b.RemainingFraction * 100, reset: b.ResetTime}
			fams[name] = f
			order = append(order, name)
		} else if l := *b.RemainingFraction * 100; l < f.left {
			f.left, f.reset = l, b.ResetTime
		}
	}
	if len(order) == 0 {
		return AccountQuota{}, fmt.Errorf("agy quota response had no limits")
	}
	var groups []agyUsageGroup
	for _, name := range order {
		f := fams[name]
		groups = append(groups, agyUsageGroup{
			ModelGroup: name,
			Buckets: []struct {
				BucketID          string   `json:"bucket_id"`
				DisplayName       string   `json:"display_name"`
				Window            string   `json:"window"`
				Label             string   `json:"label"`
				UsageFraction     *float64 `json:"usage_fraction"`
				RemainingFraction *float64 `json:"remaining_fraction"`
				UsedPercent       *float64 `json:"used_percent"`
				RemainingPercent  *float64 `json:"remaining_percent"`
				ResetTime         string   `json:"reset_time"`
				ResetInSeconds    int      `json:"reset_in_seconds"`
			}{{Window: "5h", RemainingPercent: &f.left, ResetTime: f.reset}},
		})
	}
	q := AccountQuota{Source: "agy-live", PlanType: "agy"}
	applyAgyGroups(&q, groups, now)
	if q.Primary == nil {
		return AccountQuota{}, fmt.Errorf("agy quota response had no limits")
	}
	return q, nil
}
