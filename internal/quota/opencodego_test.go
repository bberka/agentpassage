package quota_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/usage"
)

// The example reply from opencode.ai/docs/go.
const goUsage = `{"usage":{
 "rolling":{"status":"ok","percent":30,"resetsAt":"2026-11-21T15:00:00.000Z"},
 "weekly":{"status":"rate-limited","percent":100,"resetsAt":"2026-11-23T00:00:00.000Z"},
 "monthly":{"status":"ok","percent":50,"resetsAt":"2026-12-01T00:00:00.000Z"}}}`

func TestOpenCodeGoMetersBlockOnlyMeteredModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference/go/v1/usage" || r.Header.Get("Authorization") != "Bearer sk-test" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, goUsage)
	}))
	defer srv.Close()
	acct := config.AccountConfig{ID: "go", Name: "default", Backend: "opencode-go", Kind: config.KindAPIKey,
		Enabled: true, BaseURL: srv.URL + "/inference/go/openai/v1",
		ModelMeta: map[string]config.ModelMeta{
			"kimi-k3":                 {},
			"beam-free":               {Free: true},
			"iceman-contributor-free": {Free: true, TrainsOnPrompts: true},
		}}
	f := quota.New(t.TempDir(),
		func() []config.AccountConfig { return []config.AccountConfig{acct} },
		func() usage.Summary { return usage.Summary{} },
		func(string) string { return "sk-test" })

	q := f.RefreshOne(context.Background(), acct)

	if q.Error != "" {
		t.Fatalf("refresh failed: %s", q.Error)
	}
	if q.Primary == nil || q.Primary.LeftPercent != 70 || q.Secondary == nil || q.Secondary.LeftPercent != 0 {
		t.Fatalf("5h / weekly = %+v / %+v, want 70%% and 0%% left", q.Primary, q.Secondary)
	}
	if want := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC); q.Secondary.ResetsAt == nil || !q.Secondary.ResetsAt.Equal(want) {
		t.Errorf("weekly reset = %v, want %v", q.Secondary.ResetsAt, want)
	}
	if len(q.Groups) != 2 || q.Groups[1].Primary == nil || q.Groups[1].Primary.LeftPercent != 50 {
		t.Fatalf("groups = %+v, want a monthly group with 50%% left", q.Groups)
	}
	now := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	if u := q.UsageForModel("kimi-k3", now); !u.Exhausted || u.UsedPct != 100 || !u.ResetsAt.Equal(*q.Secondary.ResetsAt) {
		t.Errorf("paid model routing = %+v, want the used-up weekly meter", u)
	}
	for _, model := range []string{"beam-free", "iceman-contributor-free"} {
		if u := q.UsageForModel(model, now); u.Exhausted || u.HasData {
			t.Errorf("%s routing = %+v, want nothing: a used-up meter must not block free models", model, u)
		}
	}

	// An account whose model list apx has not read yet keeps the old behaviour.
	unknown := acct
	unknown.ModelMeta = nil
	if u := f.RefreshOne(context.Background(), unknown).UsageForModel("kimi-k3", now); u.Exhausted || u.HasData {
		t.Errorf("unknown model meta routing = %+v, want nothing", u)
	}

	// Extra usage keeps a paid model serving past a used-up meter.
	extra := acct
	extra.ExtraUsage = true
	if u := f.RefreshOne(context.Background(), extra).UsageForModel("kimi-k3", now); u.Exhausted || u.HasData {
		t.Errorf("extra usage routing = %+v, want nothing", u)
	}

	// A weekly limit the user set still blocks once the meters are live.
	acct.WeeklyLimit = 5
	for _, aq := range f.Report().Accounts {
		aq.Local7d = 5
		aq.ExtraUsage = true
		if u := aq.UsageForModel("kimi-k3", time.Now()); !u.Exhausted {
			t.Errorf("a used-up weekly limit does not block: %+v", u)
		}
	}
}

func TestOpenCodeGoUsageWithoutMetersIsAnError(t *testing.T) {
	if q, err := quota.ParseOpenCodeGoUsage([]byte(`{"usage":{}}`)); err == nil {
		t.Fatalf("got %+v, want an error", q)
	}
}
