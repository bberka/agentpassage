package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/secrets"
)

// budgetGateway serves one priced model to client keys with different spend
// caps. Each served request costs well over $0.50. The returned clock pointer
// moves the gateway's time.
func budgetGateway(t *testing.T, dir string, clock *time.Time) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+
			`"data":[{"embedding":[0.1]}],`+
			`"usage":{"prompt_tokens":1000000,"completion_tokens":1000,"total_tokens":1001000}}`)
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Default()
	cfg.Alerts.Enabled = false
	cfg.Server.LocalKey = "admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "free", Name: "free", Key: "free-key"},
		{ID: "roomy", Name: "roomy", Key: "roomy-key", DailyBudgetUSD: 100, MonthlyBudgetUSD: 100},
		{ID: "daily", Name: "daily", Key: "daily-key", DailyBudgetUSD: 0.5},
		{ID: "monthly", Name: "monthly", Key: "monthly-key", MonthlyBudgetUSD: 0.5},
	}
	cfg.Accounts = []config.AccountConfig{{
		ID: "deepseek-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true,
		BaseURL: upstream.URL, AuthStyle: config.AuthNone, Models: []string{"deepseek-v4-pro"}, MaxConcurrency: 4,
	}}
	reg, _ := descriptors.LoadRegistry(dir)
	s := New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)
	s.now = func() time.Time { return *clock }
	t.Cleanup(func() { _ = s.usage.Close() })
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

func budgetCall(t *testing.T, base, path, key string) (int, string, string) {
	t.Helper()
	body := `{"model":"deepseek/deepseek-v4-pro","messages":[{"role":"user","content":"hi"}],"input":"hi","max_tokens":8}`
	req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out), res.Header.Get("Retry-After")
}

const chatPath = "/v1/chat/completions"

func TestClientKeyDailySpendCapRefusesUntilTheNextDay(t *testing.T) {
	clock := time.Date(2026, 3, 10, 20, 40, 0, 0, time.UTC)
	base := budgetGateway(t, t.TempDir(), &clock)

	// Another key's spend must not count against this one.
	if code, body, _ := budgetCall(t, base, chatPath, "free-key"); code != http.StatusOK {
		t.Fatalf("free key: %d %s", code, body)
	}
	if code, body, _ := budgetCall(t, base, chatPath, "daily-key"); code != http.StatusOK {
		t.Fatalf("under the cap: %d %s", code, body)
	}
	code, body, retry := budgetCall(t, base, chatPath, "daily-key")
	if code != http.StatusTooManyRequests {
		t.Fatalf("over the cap: got %d %s, want 429", code, body)
	}
	for _, want := range []string{`\"daily\"`, "daily spend cap of $0.50", "resets in 3h 20m", "insufficient_quota"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal %s is missing %q", body, want)
		}
	}
	if retry != "12000" {
		t.Errorf("Retry-After = %q, want 12000", retry)
	}

	clock = time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)
	if code, body, _ := budgetCall(t, base, chatPath, "daily-key"); code != http.StatusOK {
		t.Fatalf("after midnight: %d %s", code, body)
	}
}

func TestClientKeyMonthlySpendCapRefusesUntilTheNextMonth(t *testing.T) {
	clock := time.Date(2026, 3, 10, 20, 40, 0, 0, time.UTC)
	base := budgetGateway(t, t.TempDir(), &clock)

	if code, body, _ := budgetCall(t, base, chatPath, "monthly-key"); code != http.StatusOK {
		t.Fatalf("under the cap: %d %s", code, body)
	}
	code, body, _ := budgetCall(t, base, chatPath, "monthly-key")
	if code != http.StatusTooManyRequests || !strings.Contains(body, "monthly spend cap of $0.50") || !strings.Contains(body, "resets in 21d") {
		t.Fatalf("over the cap: got %d %s", code, body)
	}
	clock = time.Date(2026, 3, 31, 23, 59, 0, 0, time.UTC)
	if code, body, _ := budgetCall(t, base, chatPath, "monthly-key"); code != http.StatusTooManyRequests || !strings.Contains(body, "resets in 1m") {
		t.Fatalf("a new day in the same month: got %d %s, want 429", code, body)
	}
	clock = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	if code, body, _ := budgetCall(t, base, chatPath, "monthly-key"); code != http.StatusOK {
		t.Fatalf("next month: %d %s", code, body)
	}
}

func TestClientKeyWithoutACapOrUnderItIsNeverRefused(t *testing.T) {
	clock := time.Date(2026, 3, 10, 20, 40, 0, 0, time.UTC)
	base := budgetGateway(t, t.TempDir(), &clock)
	for _, key := range []string{"free-key", "roomy-key", "admin-key"} {
		for i := range 3 {
			if code, body, _ := budgetCall(t, base, chatPath, key); code != http.StatusOK {
				t.Fatalf("%s request %d: %d %s", key, i+1, code, body)
			}
		}
	}
}

func TestClientKeySpendCapCoversEveryEndpointAndARestart(t *testing.T) {
	clock := time.Date(2026, 3, 10, 20, 40, 0, 0, time.UTC)
	dir := t.TempDir()
	base := budgetGateway(t, dir, &clock)
	if code, body, _ := budgetCall(t, base, chatPath, "daily-key"); code != http.StatusOK {
		t.Fatalf("under the cap: %d %s", code, body)
	}

	// A second gateway on the same data directory stands in for a restart.
	restarted := budgetGateway(t, dir, &clock)
	for _, path := range []string{
		chatPath, "/v1/responses", "/v1/messages", "/v1/embeddings", "/v1/rerank",
		"/v1/images/generations", "/v1/audio/speech", "/v1/audio/transcriptions",
	} {
		code, body, _ := budgetCall(t, restarted, path, "daily-key")
		if code != http.StatusTooManyRequests || !strings.Contains(body, "daily spend cap") {
			t.Errorf("%s: got %d %s, want 429", path, code, body)
		}
	}
	if _, body, _ := budgetCall(t, restarted, "/v1/messages", "daily-key"); !strings.Contains(body, "rate_limit_error") {
		t.Errorf("/v1/messages refusal is not an Anthropic error: %s", body)
	}
	req, _ := http.NewRequest(http.MethodGet, restarted+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer daily-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /v1/models at the cap: %d, want 200", res.StatusCode)
	}
}
