package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestCLIProxyCompatManagementEndpoints(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_mgmt_secret"
	cfg.Accounts = []config.AccountConfig{
		{ID: "agy-bb", Name: "bb", Kind: config.KindACP, Backend: "agy", Enabled: true, Models: []string{"gemini-4-neon"}},
		{ID: "claude-main", Name: "main", Kind: config.KindACP, Backend: "claude", Enabled: true, Models: []string{"fable"}},
		{ID: "codex-bb", Name: "bb", Kind: config.KindACP, Backend: "codex", Enabled: true, Models: []string{"gpt-6-luna"}},
		{ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, Models: []string{"deepseek-chat"}},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := gateway.New(dir, cfg, sec, reg, logs)
	defer srv.Stop(context.Background())
	h := srv.Handler()

	// 1. Auth via X-Management-Key header works on /v0/management/auth-files
	req := httptest.NewRequest(http.MethodGet, "/v0/management/auth-files", nil)
	req.Header.Set("X-Management-Key", "apx_mgmt_secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /v0/management/auth-files, got %d: %s", rec.Code, rec.Body.String())
	}
	var af struct {
		Files []struct {
			AuthIndex string `json:"auth_index"`
			Provider  string `json:"provider"`
			Name      string `json:"name"`
			ProjectID string `json:"project_id"`
		} `json:"files"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &af); err != nil {
		t.Fatalf("decode auth-files: %v", err)
	}
	if af.Total != 4 || len(af.Files) != 4 {
		t.Fatalf("expected 4 auth files, got %+v", af)
	}
	if af.Files[0].Provider != "antigravity" || af.Files[0].AuthIndex != "agy-bb" || af.Files[0].ProjectID == "" {
		t.Fatalf("expected agy mapped to antigravity with project_id, got %+v", af.Files[0])
	}

	// 2. Unauthorized without management key
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/v0/management/auth-files", nil)
	recNoAuth := httptest.NewRecorder()
	h.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", recNoAuth.Code)
	}

	// 3. POST /v0/management/api-call synthesizes upstream quota responses for Codex, Claude, and Antigravity
	for _, tc := range []struct {
		authIndex string
		url       string
		wantKey   string
	}{
		{"codex-bb", "https://chatgpt.com/backend-api/wham/usage", "rate_limit"},
		{"claude-main", "https://api.anthropic.com/api/oauth/usage", "seven_day_fable"},
		{"agy-bb", "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", "models"},
		{"agy-bb", "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", "groups"},
		{"claude-main", "https://api.anthropic.com/api/oauth/usage", "limits"},
		{"agy-bb", "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist", "credits"},
		{"agy-bb", "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchUserCredits", "credits"},
		{"deepseek-main", "https://api.deepseek.com/user/balance", "balance_infos"},
	} {
		payload, _ := json.Marshal(map[string]any{
			"auth_index": tc.authIndex,
			"method":     "GET",
			"url":        tc.url,
		})
		rCall := httptest.NewRequest(http.MethodPost, "/v0/management/api-call", bytes.NewReader(payload))
		rCall.Header.Set("Authorization", "Bearer apx_mgmt_secret")
		wCall := httptest.NewRecorder()
		h.ServeHTTP(wCall, rCall)
		if wCall.Code != http.StatusOK {
			t.Fatalf("api-call %s failed: %d %s", tc.authIndex, wCall.Code, wCall.Body.String())
		}
		var env struct {
			StatusCode int    `json:"status_code"`
			Body       string `json:"body"`
		}
		if err := json.Unmarshal(wCall.Body.Bytes(), &env); err != nil || env.StatusCode != 200 {
			t.Fatalf("bad api-call envelope for %s: %s", tc.authIndex, wCall.Body.String())
		}
		var inner map[string]any
		if err := json.Unmarshal([]byte(env.Body), &inner); err != nil {
			t.Fatalf("bad inner JSON body for %s: %v", tc.authIndex, err)
		}
		if _, ok := inner[tc.wantKey]; !ok {
			t.Fatalf("expected key %q in %s body, got %s", tc.wantKey, tc.authIndex, env.Body)
		}
	}

	// 4. GET /v0/management/usage, /v0/management/usage-queue, /v0/management/config, /v0/management/auth-files/models, /v0/management/auth-files/download, /v8/management/auth-files
	for _, path := range []string{
		"/v0/management/usage",
		"/v0/management/usage-queue",
		"/v0/management/config",
		"/v0/management/latest-version",
		"/v0/management/auth-files/models?name=antigravity-bb.json",
		"/v0/management/auth-files/download?name=antigravity-bb.json",
		"/v8/management/auth-files",
	} {
		r2 := httptest.NewRequest(http.MethodGet, path, nil)
		r2.Header.Set("X-Management-Key", "apx_mgmt_secret")
		w2 := httptest.NewRecorder()
		h.ServeHTTP(w2, r2)
		if w2.Code != http.StatusOK {
			t.Fatalf("expected 200 on %s, got %d: %s", path, w2.Code, w2.Body.String())
		}
	}
}

func TestCLIProxyCompatHidesDisabledModelsAndAllDisabledAccounts(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_mgmt_secret"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:              "agy-bb",
			Name:            "bb",
			Kind:            config.KindACP,
			Backend:         "agy",
			Enabled:         true,
			AvailableModels: []string{"gemini-4-neon", "claude-sonnet-5-5"},
			Models:          []string{"gemini-4-neon", "claude-sonnet-5-5"},
		},
		{
			ID:              "codex-off",
			Name:            "off",
			Kind:            config.KindACP,
			Backend:         "codex",
			Enabled:         true,
			AvailableModels: []string{"gpt-6-luna"},
			DisabledModels:  []string{"gpt-6-luna"},
		},
	}
	cfg.Models = []config.ModelOverride{
		{ID: "agy/claude-sonnet-5-5", Hidden: true},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := gateway.New(dir, cfg, sec, reg, logs)
	defer srv.Stop(context.Background())
	h := srv.Handler()

	// /v0/management/auth-files/models excludes globally hidden models.
	reqModels := httptest.NewRequest(http.MethodGet, "/v0/management/auth-files/models?name=antigravity-bb.json", nil)
	reqModels.Header.Set("X-Management-Key", "apx_mgmt_secret")
	recModels := httptest.NewRecorder()
	h.ServeHTTP(recModels, reqModels)
	if recModels.Code != http.StatusOK {
		t.Fatalf("auth-files/models status %d: %s", recModels.Code, recModels.Body.String())
	}
	var mResp struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(recModels.Body.Bytes(), &mResp); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if len(mResp.Models) != 1 || mResp.Models[0].ID != "gemini-4-neon" {
		t.Fatalf("expected only gemini-4-neon, got %+v", mResp.Models)
	}

	// /v0/management/auth-files marks an account with all models disabled as disabled/unavailable.
	reqAF := httptest.NewRequest(http.MethodGet, "/v0/management/auth-files", nil)
	reqAF.Header.Set("X-Management-Key", "apx_mgmt_secret")
	recAF := httptest.NewRecorder()
	h.ServeHTTP(recAF, reqAF)
	if recAF.Code != http.StatusOK {
		t.Fatalf("auth-files status %d: %s", recAF.Code, recAF.Body.String())
	}
	var afResp struct {
		Files []struct {
			ID          string `json:"id"`
			Disabled    bool   `json:"disabled"`
			Unavailable bool   `json:"unavailable"`
			Status      string `json:"status"`
		} `json:"files"`
	}
	if err := json.Unmarshal(recAF.Body.Bytes(), &afResp); err != nil {
		t.Fatalf("decode auth-files: %v", err)
	}
	byID := map[string]struct {
		disabled, unavailable bool
		status                string
	}{}
	for _, f := range afResp.Files {
		byID[f.ID] = struct {
			disabled, unavailable bool
			status                string
		}{f.Disabled, f.Unavailable, f.Status}
	}
	if byID["agy-bb"].disabled || byID["agy-bb"].status != "active" {
		t.Fatalf("agy-bb should stay active, got %+v", byID["agy-bb"])
	}
	if !byID["codex-off"].disabled || !byID["codex-off"].unavailable || byID["codex-off"].status != "disabled" {
		t.Fatalf("codex-off with all models disabled should be marked disabled, got %+v", byID["codex-off"])
	}
}

func TestCLIProxyCompatOmitsDisabledAccountsCompletely(t *testing.T) {
	var upstreamHits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"5.00"}]}`))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_mgmt_secret"
	cfg.Accounts = []config.AccountConfig{
		{ID: "agy-on", Name: "on", Kind: config.KindACP, Backend: "agy", Enabled: true, Models: []string{"gemini-4-neon"}},
		{ID: "ds-off", Name: "off", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: false, BaseURL: upstream.URL, Models: []string{"deepseek-chat"}},
	}

	sec := secrets.NewFileOnly(dir)
	_ = sec.Set("ds-off", "sk-test")
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := gateway.New(dir, cfg, sec, reg, logs)
	defer srv.Stop(context.Background())
	h := srv.Handler()

	// 1. /v0/management/auth-files and /v8/management/auth-files omit disabled accounts.
	for _, path := range []string{"/v0/management/auth-files", "/v8/management/auth-files"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Management-Key", "apx_mgmt_secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", path, rec.Code, rec.Body.String())
		}
		var af struct {
			Files []struct {
				ID string `json:"id"`
			} `json:"files"`
			Total int `json:"total"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &af); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if af.Total != 1 || len(af.Files) != 1 || af.Files[0].ID != "agy-on" {
			t.Fatalf("%s: expected only agy-on, got %+v", path, af)
		}
	}

	// 2. /v0/management/auth-files/download returns 404 for disabled account.
	reqDL := httptest.NewRequest(http.MethodGet, "/v0/management/auth-files/download?name=deepseek-off.json", nil)
	reqDL.Header.Set("X-Management-Key", "apx_mgmt_secret")
	recDL := httptest.NewRecorder()
	h.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on auth-files/download for disabled account, got %d: %s", recDL.Code, recDL.Body.String())
	}

	// 3. POST /v0/management/api-call returns 404 envelope for disabled account and never pulls quota.
	payload, _ := json.Marshal(map[string]any{
		"auth_index": "ds-off",
		"method":     "GET",
		"url":        "https://api.deepseek.com/user/balance",
	})
	reqCall := httptest.NewRequest(http.MethodPost, "/v0/management/api-call", bytes.NewReader(payload))
	reqCall.Header.Set("Authorization", "Bearer apx_mgmt_secret")
	recCall := httptest.NewRecorder()
	h.ServeHTTP(recCall, reqCall)
	if recCall.Code != http.StatusOK {
		t.Fatalf("api-call status %d: %s", recCall.Code, recCall.Body.String())
	}
	var env struct {
		StatusCode int `json:"status_code"`
	}
	if err := json.Unmarshal(recCall.Body.Bytes(), &env); err != nil || env.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 envelope for disabled account, got %s", recCall.Body.String())
	}

	// 4. GET /admin/quota and POST /admin/quota/refresh?account=ds-off omit disabled account and do not pull.
	reqQ := httptest.NewRequest(http.MethodPost, "/admin/quota/refresh?account=ds-off", nil)
	reqQ.Header.Set("Authorization", "Bearer apx_mgmt_secret")
	recQ := httptest.NewRecorder()
	h.ServeHTTP(recQ, reqQ)
	if recQ.Code != http.StatusOK {
		t.Fatalf("admin quota refresh status %d: %s", recQ.Code, recQ.Body.String())
	}
	var qRep struct {
		Accounts []struct {
			AccountID string `json:"account_id"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(recQ.Body.Bytes(), &qRep); err != nil {
		t.Fatalf("decode quota report: %v", err)
	}
	if len(qRep.Accounts) != 1 || qRep.Accounts[0].AccountID != "agy-on" {
		t.Fatalf("expected only agy-on in quota report, got %+v", qRep.Accounts)
	}
	if upstreamHits != 0 {
		t.Fatalf("expected disabled account not to trigger upstream quota pull, got %d hits", upstreamHits)
	}
}
