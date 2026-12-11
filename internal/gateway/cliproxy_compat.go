package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/router"
)

// registerCLIProxyCompatRoutes mounts CLIProxyAPI-compatible Management & Usage endpoints
// (/v0/management/* and /v8/management/*) backed by apx's own LiveQuota() and LiveUsage()
// data so external control surfaces (such as T3 Code's Usage Providers -> Add hub) can
// display all pooled apx accounts in one place without extra upstream calls or token exposure.
func (s *Server) registerCLIProxyCompatRoutes(mux *http.ServeMux) {
	for _, prefix := range []string{"/v0/management", "/v8/management"} {
		mux.HandleFunc("GET "+prefix+"/auth-files", s.withAdminAuth(s.handleCLIProxyAuthFiles))
		mux.HandleFunc("GET "+prefix+"/auth-files/models", s.withAdminAuth(s.handleCLIProxyAuthFileModels))
		mux.HandleFunc("GET "+prefix+"/auth-files/download", s.withAdminAuth(s.handleCLIProxyAuthFileDownload))
		mux.HandleFunc("POST "+prefix+"/api-call", s.withAdminAuth(s.handleCLIProxyAPICall))
		mux.HandleFunc("GET "+prefix+"/usage", s.withAdminAuth(s.handleCLIProxyUsage))
		mux.HandleFunc("GET "+prefix+"/usage-queue", s.withAdminAuth(s.handleCLIProxyUsageQueue))
		mux.HandleFunc("GET "+prefix+"/config", s.withAdminAuth(s.handleCLIProxyConfig))
		mux.HandleFunc("GET "+prefix+"/latest-version", s.withAdminAuth(s.handleCLIProxyLatestVersion))
		mux.HandleFunc(prefix+"/", s.withAdminAuth(s.handleCLIProxyUnknown))
	}
	mux.HandleFunc("GET /usage-queue", s.withAdminAuth(s.handleCLIProxyUsageQueue))
}

func cliProxyProjectID(acct config.AccountConfig) string {
	var b strings.Builder
	b.WriteString("apx-")
	for _, r := range strings.ToLower(acct.Backend + "-" + acct.Name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) < 6 {
		out += "-proj"
	}
	return out
}

func cliProxyProviderName(backend string) string {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "agy":
		return "antigravity"
	case "gemini":
		return "gemini-cli"
	case "grok":
		// CLIProxyAPI clients such as T3 Code read Grok usage under "xai".
		return "xai"
	default:
		return strings.ToLower(strings.TrimSpace(backend))
	}
}

func (s *Server) handleCLIProxyConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.Config()
	writeJSON(w, http.StatusOK, map[string]any{
		"port":                     cfg.Server.Port,
		"usage-statistics-enabled": true,
		"source":                   "agentpassage",
		"version":                  Version,
	})
}

func (s *Server) handleCLIProxyLatestVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"latest-version": Version,
	})
}

func (s *Server) handleCLIProxyAuthFileModels(w http.ResponseWriter, r *http.Request) {
	cfg := s.Config()
	target := strings.TrimSpace(r.URL.Query().Get("name"))
	if target == "" {
		target = strings.TrimSpace(r.URL.Query().Get("auth_index"))
	}
	models := make([]map[string]any, 0)
	for _, acct := range cfg.Accounts {
		if !acct.Enabled {
			continue
		}
		prov := cliProxyProviderName(acct.Backend)
		fileName := fmt.Sprintf("%s-%s.json", prov, acct.Name)
		if target != "" && target != fileName && target != acct.ID && target != acct.Backend+"/"+acct.Name {
			continue
		}
		enabled, _ := enabledAccountModels(cfg, acct)
		for _, m := range enabled {
			disp := router.Label(router.ModelEntry{ID: m, Backend: acct.Backend, Upstream: m, DisplayName: acct.ModelLabels[m]})
			for _, ov := range cfg.Models {
				// Overrides saved under the old doubled ID still apply.
				if (ov.ID == router.PooledModelID(acct.Backend, m) || ov.ID == acct.Backend+"/"+m) && ov.DisplayName != "" {
					disp = ov.DisplayName
				}
			}
			models = append(models, map[string]any{
				"id":           m,
				"display_name": disp,
				"type":         prov,
				"owned_by":     prov,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"models": models,
	})
}

// isModelHiddenOnAccount reports whether upstream model m on acct is hidden by
// a ModelOverride in cfg.Models (matched by pooled, legacy, direct, prefixed,
// or bare ID, as well as the effort-stripped base model ID).
func isModelHiddenOnAccount(cfg *config.Config, acct config.AccountConfig, m string) bool {
	if cfg == nil || len(cfg.Models) == 0 {
		return false
	}
	check := func(id string) bool {
		poolID := router.PooledModelID(acct.Backend, id)
		legacyID := acct.Backend + "/" + id
		directID := acct.Backend + "/" + acct.Name + "/" + id
		prefID := acct.EffectivePrefix() + id
		for _, ov := range cfg.Models {
			if !ov.Hidden {
				continue
			}
			switch ov.ID {
			case poolID, legacyID, directID, prefID, id:
				return true
			}
		}
		return false
	}
	if check(m) {
		return true
	}
	base, eff, _ := router.SplitModelEffort(m)
	return eff != "" && check(base)
}

// enabledAccountModels returns the non-alias, non-disabled, non-hidden models
// configured on acct. known is false when the account has no models recorded
// yet, so callers do not treat an undiscovered account as having all models
// disabled.
func enabledAccountModels(cfg *config.Config, acct config.AccountConfig) (models []string, known bool) {
	if len(acct.Models) == 0 && len(acct.AvailableModels) == 0 && len(acct.DisabledModels) == 0 {
		return nil, false
	}
	disabled := make(map[string]bool, len(acct.DisabledModels))
	for _, m := range acct.DisabledModels {
		disabled[m] = true
	}
	out := make([]string, 0, len(acct.Models))
	for _, m := range acct.Models {
		m = strings.TrimSpace(m)
		if m == "" || acct.IsLabelAlias(m) || disabled[m] || isModelHiddenOnAccount(cfg, acct, m) {
			continue
		}
		out = append(out, m)
	}
	return out, true
}

func modelQuotaGroup(acct config.AccountConfig, m string) string {
	if gid := quota.GroupForModel(acct.Backend, m); gid != "" {
		return gid
	}
	if lbl := acct.ModelLabels[m]; lbl != "" {
		return quota.GroupForModel(acct.Backend, lbl)
	}
	return ""
}

// enabledAccountQuotaGroups reports which model-scoped quota groups are active
// for acct, and whether every known model on acct has been disabled.
func enabledAccountQuotaGroups(cfg *config.Config, acct config.AccountConfig) (groupEnabled func(gid string) bool, allDisabled bool) {
	enabled, known := enabledAccountModels(cfg, acct)
	if !known {
		return func(string) bool { return true }, false
	}
	if len(enabled) == 0 {
		return func(string) bool { return false }, true
	}
	enabledGroups := make(map[string]bool)
	for _, m := range enabled {
		if gid := modelQuotaGroup(acct, m); gid != "" {
			enabledGroups[gid] = true
		}
	}
	anyKnownGroup := len(enabledGroups) > 0
	if !anyKnownGroup {
		for _, m := range acct.AvailableModels {
			if modelQuotaGroup(acct, m) != "" {
				anyKnownGroup = true
				break
			}
		}
	}
	if !anyKnownGroup {
		for _, m := range acct.DisabledModels {
			if modelQuotaGroup(acct, m) != "" {
				anyKnownGroup = true
				break
			}
		}
	}
	if !anyKnownGroup {
		return func(string) bool { return true }, false
	}
	return func(gid string) bool {
		return enabledGroups[strings.ToLower(strings.TrimSpace(gid))]
	}, false
}

// handleCLIProxyAuthFileDownload returns safe synthetic auth-file metadata (never raw tokens)
// for clients that inspect auth-file fields such as project_id or email via /auth-files/download.
func (s *Server) handleCLIProxyAuthFileDownload(w http.ResponseWriter, r *http.Request) {
	cfg := s.Config()
	target := strings.TrimSpace(r.URL.Query().Get("name"))
	if target == "" {
		target = strings.TrimSpace(r.URL.Query().Get("auth_index"))
	}
	for _, acct := range cfg.Accounts {
		if !acct.Enabled {
			continue
		}
		prov := cliProxyProviderName(acct.Backend)
		fileName := fmt.Sprintf("%s-%s.json", prov, acct.Name)
		if target != fileName && target != acct.ID && target != acct.Backend+"/"+acct.Name {
			continue
		}
		out := map[string]any{
			"type":       prov,
			"provider":   prov,
			"email":      acct.Backend + "/" + acct.Name,
			"account_id": acct.ID,
			"label":      acct.Backend + "/" + acct.Name,
		}
		if prov == "antigravity" || prov == "gemini-cli" {
			projID := cliProxyProjectID(acct)
			out["project_id"] = projID
			out["project"] = projID
			out["cloudaicompanionProject"] = projID
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	writeOpenAIError(w, http.StatusNotFound, "not_found", "auth file not found")
}

func (s *Server) handleCLIProxyAuthFiles(w http.ResponseWriter, r *http.Request) {
	cfg := s.Config()
	qRep := s.LiveQuota()
	qByID := make(map[string]quota.AccountQuota, len(qRep.Accounts))
	for _, q := range qRep.Accounts {
		qByID[q.AccountID] = q
	}

	now := time.Now().UTC().Format(time.RFC3339)
	filterName := strings.TrimSpace(r.URL.Query().Get("name"))
	filterIdx := strings.TrimSpace(r.URL.Query().Get("auth_index"))

	files := make([]map[string]any, 0, len(cfg.Accounts))
	for _, acct := range cfg.Accounts {
		if !acct.Enabled {
			continue
		}
		prov := cliProxyProviderName(acct.Backend)
		fileName := fmt.Sprintf("%s-%s.json", prov, acct.Name)
		if filterName != "" && filterName != fileName && filterName != acct.ID {
			continue
		}
		if filterIdx != "" && filterIdx != acct.ID {
			continue
		}

		authKind := "oauth"
		if acct.Kind == config.KindAPIKey {
			authKind = "api_key"
		}
		enabledModels, knownModels := enabledAccountModels(cfg, acct)
		allModelsDisabled := knownModels && len(enabledModels) == 0
		disabled := allModelsDisabled
		status := "active"
		statusMsg := ""
		if allModelsDisabled {
			status = "disabled"
			statusMsg = "all models disabled"
		}

		q := qByID[acct.ID]
		plan := q.PlanType
		if plan == "" {
			plan = prov
		}
		updatedAt := now
		if !q.CheckedAt.IsZero() {
			updatedAt = q.CheckedAt.UTC().Format(time.RFC3339)
		}

		meta := map[string]any{
			"account_id": acct.ID,
			"email":      acct.Backend + "/" + acct.Name,
			"plan_type":  plan,
			"backend":    acct.Backend,
		}
		attrs := map[string]any{
			"account_id": acct.ID,
			"email":      acct.Backend + "/" + acct.Name,
			"plan_type":  plan,
		}
		entry := map[string]any{
			"id":             acct.ID,
			"auth_index":     acct.ID,
			"name":           fileName,
			"provider":       prov,
			"type":           prov,
			"auth_kind":      authKind,
			"label":          acct.Backend + "/" + acct.Name,
			"account":        acct.Backend + "/" + acct.Name,
			"email":          acct.Backend + "/" + acct.Name,
			"account_id":     acct.ID,
			"account_type":   plan,
			"disabled":       disabled,
			"unavailable":    disabled,
			"status":         status,
			"status_message": statusMsg,
			"source":         "apx",
			"created_at":     now,
			"updated_at":     updatedAt,
			"modtime":        updatedAt,
			"metadata":       meta,
			"attributes":     attrs,
			"id_token": map[string]any{
				"chatgpt_account_id": acct.ID,
				"email":              acct.Backend + "/" + acct.Name,
				"plan_type":          plan,
			},
		}
		if prov == "antigravity" || prov == "gemini-cli" {
			projID := cliProxyProjectID(acct)
			entry["project_id"] = projID
			entry["project"] = projID
			entry["cloudaicompanionProject"] = projID
			meta["project_id"] = projID
			meta["project"] = projID
			meta["cloudaicompanionProject"] = projID
			attrs["project_id"] = projID
			attrs["project"] = projID
			attrs["cloudaicompanionProject"] = projID
		}
		files = append(files, entry)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"observed_at": now,
		"files":       files,
		"total":       len(files),
	})
}

type cliProxyAPICallReq struct {
	AuthIndex string            `json:"auth_index"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Header    map[string]string `json:"header"`
	Data      any               `json:"data"`
}

func (s *Server) handleCLIProxyAPICall(w http.ResponseWriter, r *http.Request) {
	var req cliProxyAPICallReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON body: "+err.Error())
		return
	}

	cfg := s.Config()
	acct := cfg.FindAccount(req.AuthIndex)
	if acct == nil {
		// Also match by "<provider>-<name>.json" or "<backend>/<name>"
		for i := range cfg.Accounts {
			a := &cfg.Accounts[i]
			prov := cliProxyProviderName(a.Backend)
			if req.AuthIndex == fmt.Sprintf("%s-%s.json", prov, a.Name) || req.AuthIndex == a.Backend+"/"+a.Name {
				acct = a
				break
			}
		}
	}
	if acct == nil || !acct.Enabled {
		writeJSON(w, http.StatusOK, map[string]any{
			"status_code": http.StatusNotFound,
			"header":      map[string][]string{"Content-Type": {"application/json"}},
			"body":        `{"error":"account not found"}`,
		})
		return
	}

	qRep := s.LiveQuota()
	var aq *quota.AccountQuota
	for i := range qRep.Accounts {
		if qRep.Accounts[i].AccountID == acct.ID {
			cp := qRep.Accounts[i]
			aq = &cp
			break
		}
	}
	// If quota hasn't been fetched yet on a live daemon, refresh this single account on demand
	// with a bounded timeout so external hub polls never stall.
	if s.Running() && (aq == nil || (aq.CheckedAt.IsZero() && aq.Primary == nil && aq.Secondary == nil && aq.Credits == "")) {
		qCtx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		refreshed, err := s.RefreshQuotaNow(qCtx, acct.ID)
		cancel()
		if err == nil {
			for i := range refreshed.Accounts {
				if refreshed.Accounts[i].AccountID == acct.ID {
					cp := refreshed.Accounts[i]
					aq = &cp
					break
				}
			}
		}
	}
	if aq == nil {
		aq = &quota.AccountQuota{
			AccountID:   acct.ID,
			AccountName: acct.Backend + "/" + acct.Name,
			Backend:     acct.Backend,
			Kind:        acct.Kind,
			Source:      "local-tracked",
		}
	}

	statusCode, payload := synthesizeCLIProxyUpstreamResponse(cfg, *acct, *aq, req.URL, time.Now())
	bodyBytes, _ := json.Marshal(payload)

	writeJSON(w, http.StatusOK, map[string]any{
		"status_code": statusCode,
		"header": map[string][]string{
			"Content-Type": {"application/json"},
		},
		"body": string(bodyBytes),
	})
}

func synthesizeCLIProxyUpstreamResponse(cfg *config.Config, acct config.AccountConfig, aq quota.AccountQuota, reqURL string, now time.Time) (int, any) {
	if cfg != nil && cfg.UI.EffectiveCascadeExhaustedQuota() {
		aq = quota.CascadeAccountExhausted(aq)
	}
	lowerURL := strings.ToLower(reqURL)
	backend := strings.ToLower(acct.Backend)

	switch {
	case strings.Contains(lowerURL, "wham/usage") || backend == "codex":
		return http.StatusOK, buildCodexWhamPayload(aq, now)

	case strings.Contains(lowerURL, "oauth/usage") || backend == "claude":
		return http.StatusOK, buildClaudeOAuthUsagePayload(cfg, acct, aq, now)

	case strings.Contains(lowerURL, "loadcodeassist"):
		tierID := "g1-pro-tier"
		tierName := "Antigravity"
		if aq.PlanType != "" {
			tierName = aq.PlanType
		}
		projID := cliProxyProjectID(acct)
		return http.StatusOK, map[string]any{
			"currentTier":             map[string]any{"id": tierID, "name": tierName},
			"paidTier":                map[string]any{"id": tierID, "name": tierName},
			"cloudaicompanionProject": projID,
			"project_id":              projID,
			"project":                 projID,
			"credits":                 []any{},
		}

	case strings.Contains(lowerURL, "retrieveuserquotasummary"):
		return http.StatusOK, buildAntigravityQuotaSummaryPayload(cfg, acct, aq)

	case strings.Contains(lowerURL, "fetchavailablemodels") || strings.Contains(lowerURL, "retrieveuserquota") || backend == "agy":
		return http.StatusOK, buildAntigravityQuotaPayload(cfg, acct, aq, now)

	case strings.Contains(lowerURL, "v1/billing") || backend == "grok":
		return http.StatusOK, buildGrokBillingPayload(aq)

	case strings.Contains(lowerURL, "user/balance") || backend == "deepseek":
		bal := strings.TrimPrefix(strings.TrimSpace(aq.Credits), "bal:")
		bal = strings.TrimSpace(bal)
		fields := strings.Fields(bal)
		amount := "0.00"
		currency := "USD"
		if len(fields) >= 1 {
			amount = fields[0]
		}
		if len(fields) >= 2 {
			currency = fields[1]
		}
		avail := aq.Primary == nil || aq.Primary.LeftPercent > 0
		return http.StatusOK, map[string]any{
			"is_available": avail,
			"balance_infos": []map[string]any{
				{
					"currency":          currency,
					"total_balance":     amount,
					"granted_balance":   "0.00",
					"topped_up_balance": amount,
				},
			},
		}

	default:
		return http.StatusOK, aq
	}
}

func buildCodexWhamPayload(aq quota.AccountQuota, now time.Time) map[string]any {
	toWhamWin := func(w *quota.Window) map[string]any {
		if w == nil {
			return nil
		}
		winSecs := w.WindowMins * 60
		if winSecs <= 0 {
			winSecs = 18000
		}
		var resetAt int64
		var resetAfter int64
		if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
			resetAt = w.ResetsAt.Unix()
			if d := int64(w.ResetsAt.Sub(now).Seconds()); d > 0 {
				resetAfter = d
			}
		}
		return map[string]any{
			"used_percent":         int(math.Round(w.UsedPercent)),
			"limit_window_seconds": winSecs,
			"reset_after_seconds":  resetAfter,
			"reset_at":             resetAt,
		}
	}

	rateLimit := map[string]any{
		"allowed":       true,
		"limit_reached": false,
	}
	if pw := toWhamWin(aq.Primary); pw != nil {
		rateLimit["primary_window"] = pw
		if aq.Primary.LeftPercent <= 0 {
			rateLimit["limit_reached"] = true
		}
	}
	if sw := toWhamWin(aq.Secondary); sw != nil {
		rateLimit["secondary_window"] = sw
		if aq.Secondary.LeftPercent <= 0 {
			rateLimit["limit_reached"] = true
		}
	}
	plan := aq.PlanType
	if plan == "" {
		plan = "free"
	}
	return map[string]any{
		"plan_type":  plan,
		"rate_limit": rateLimit,
		"credits": map[string]any{
			"has_credits": aq.Credits != "",
			"unlimited":   strings.Contains(strings.ToLower(aq.Credits), "unlimited"),
			"balance":     aq.Credits,
		},
	}
}

func buildClaudeOAuthUsagePayload(cfg *config.Config, acct config.AccountConfig, aq quota.AccountQuota, now time.Time) map[string]any {
	toBucket := func(w *quota.Window) map[string]any {
		if w == nil {
			return nil
		}
		out := map[string]any{
			"utilization": w.UsedPercent,
		}
		if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
			out["resets_at"] = w.ResetsAt.UTC().Format(time.RFC3339)
		} else {
			out["resets_at"] = nil
		}
		return out
	}

	res := map[string]any{
		"five_hour":        nil,
		"seven_day":        nil,
		"seven_day_opus":   nil,
		"seven_day_sonnet": nil,
		"seven_day_fable":  nil,
		"extra_usage": map[string]any{
			"is_enabled":    false,
			"monthly_limit": nil,
			"used_credits":  nil,
			"utilization":   nil,
		},
	}

	groupEnabled, allDisabled := enabledAccountQuotaGroups(cfg, acct)
	if allDisabled {
		res["limits"] = []map[string]any{}
		return res
	}

	assign := func(w *quota.Window) {
		if w == nil {
			return
		}
		l := strings.ToLower(w.Label)
		switch {
		case strings.Contains(l, "5h") || strings.Contains(l, "session") || strings.Contains(l, "hour"):
			res["five_hour"] = toBucket(w)
		case strings.Contains(l, "sonnet"):
			if groupEnabled("sonnet") {
				res["seven_day_sonnet"] = toBucket(w)
			}
		case strings.Contains(l, "fable"):
			if groupEnabled("fable") {
				res["seven_day_fable"] = toBucket(w)
			}
		case strings.Contains(l, "opus"):
			if groupEnabled("opus") {
				res["seven_day_opus"] = toBucket(w)
			}
		default:
			if res["seven_day"] == nil {
				res["seven_day"] = toBucket(w)
			} else if res["seven_day_opus"] == nil && groupEnabled("opus") {
				res["seven_day_opus"] = toBucket(w)
			}
		}
	}
	assign(aq.Primary)
	assign(aq.Secondary)
	for _, g := range aq.Groups {
		assign(g.Primary)
		assign(g.Secondary)
	}

	// Newer clients (T3 Code) read model-specific weekly limits from "limits"
	// entries of kind "weekly_scoped" rather than the seven_day_<model> fields.
	limits := []map[string]any{}
	addScoped := func(w *quota.Window) {
		if w == nil {
			return
		}
		name := claudeScopedModelName(w.Label)
		if name == "" || !groupEnabled(name) {
			return
		}
		l := map[string]any{
			"kind":    "weekly_scoped",
			"percent": w.UsedPercent,
			"scope":   map[string]any{"model": map[string]any{"display_name": name}},
		}
		if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
			l["resets_at"] = w.ResetsAt.UTC().Format(time.RFC3339)
		}
		limits = append(limits, l)
	}
	addScoped(aq.Primary)
	addScoped(aq.Secondary)
	for _, g := range aq.Groups {
		addScoped(g.Primary)
		addScoped(g.Secondary)
	}
	res["limits"] = limits
	return res
}

// claudeScopedModelName returns the model a Claude weekly window is limited to
// ("Fable", "Opus", "Sonnet"), or "" for the account-wide 5h and weekly windows.
func claudeScopedModelName(label string) string {
	l := strings.ToLower(label)
	for _, m := range []string{"Fable", "Opus", "Sonnet"} {
		if strings.Contains(l, strings.ToLower(m)) {
			return m
		}
	}
	return ""
}

// buildAntigravityQuotaSummaryPayload answers retrieveUserQuotaSummary, the
// call T3 Code uses for Antigravity usage. Each quota group becomes a group of
// buckets keyed by bucketId ("gemini-*" or "3p-*" so the client names the
// family) with a "5h" or "weekly" window.
func buildAntigravityQuotaSummaryPayload(cfg *config.Config, acct config.AccountConfig, aq quota.AccountQuota) map[string]any {
	type src struct {
		prefix, name string
		windows      []*quota.Window
	}
	groupEnabled, _ := enabledAccountQuotaGroups(cfg, acct)
	var srcs []src
	if len(aq.Groups) > 0 {
		for _, g := range aq.Groups {
			if !groupEnabled(g.ID) {
				continue
			}
			prefix := g.ID + "-"
			switch g.ID {
			case quota.GroupGemini:
				prefix = "gemini-"
			case quota.GroupClaudeGPT:
				prefix = "3p-"
			}
			name := g.Name
			if name == "" {
				name = g.ID
			}
			srcs = append(srcs, src{prefix, name, []*quota.Window{g.Primary, g.Secondary}})
		}
	} else if groupEnabled(quota.GroupGemini) {
		srcs = append(srcs, src{"gemini-", "Gemini Models", []*quota.Window{aq.Primary, aq.Secondary}})
	}

	groups := []map[string]any{}
	all := []map[string]any{}
	for _, sg := range srcs {
		buckets := []map[string]any{}
		for _, w := range sg.windows {
			if w == nil {
				continue
			}
			win := antigravitySummaryWindowName(w)
			b := map[string]any{
				"bucketId":          sg.prefix + win,
				"window":            win,
				"remainingFraction": math.Round(math.Max(0, math.Min(1, w.LeftPercent/100.0))*1000) / 1000,
			}
			if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
				b["resetTime"] = w.ResetsAt.UTC().Format(time.RFC3339)
			}
			buckets = append(buckets, b)
			all = append(all, b)
		}
		if len(buckets) > 0 {
			groups = append(groups, map[string]any{"displayName": sg.name, "buckets": buckets})
		}
	}
	return map[string]any{"groups": groups, "buckets": all}
}

// antigravitySummaryWindowName maps a quota window to the summary API's window
// name: "weekly" for multi-day windows, "5h" otherwise.
func antigravitySummaryWindowName(w *quota.Window) string {
	l := strings.ToLower(w.Label)
	if w.WindowMins >= 24*60 || strings.Contains(l, "week") || strings.Contains(l, "7d") {
		return "weekly"
	}
	return "5h"
}

func buildAntigravityQuotaPayload(cfg *config.Config, acct config.AccountConfig, aq quota.AccountQuota, now time.Time) map[string]any {
	minRem := func(windows ...*quota.Window) (float64, string) {
		remFrac := 1.0
		var resetStr string
		for _, w := range windows {
			if w == nil {
				continue
			}
			f := math.Max(0, math.Min(1, w.LeftPercent/100.0))
			if f < remFrac {
				remFrac = f
				if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
					resetStr = w.ResetsAt.UTC().Format(time.RFC3339)
				}
			}
			if resetStr == "" && w.ResetsAt != nil && !w.ResetsAt.IsZero() {
				resetStr = w.ResetsAt.UTC().Format(time.RFC3339)
			}
		}
		return math.Round(remFrac*1000) / 1000, resetStr
	}

	defaultRem, defaultReset := minRem(aq.Primary, aq.Secondary)
	groupByID := make(map[string]quota.QuotaGroup, len(aq.Groups))
	for _, g := range aq.Groups {
		groupByID[g.ID] = g
	}

	modelList, knownModels := enabledAccountModels(cfg, acct)
	if !knownModels {
		modelList = []string{"gemini-4-hydrogen", "gemini-3.8-flash"}
	}
	modelsMap := make(map[string]any, len(modelList))
	quotaBuckets := make([]map[string]any, 0, len(modelList))
	for _, m := range modelList {
		remRounded, resetStr := defaultRem, defaultReset
		if gid := quota.GroupForModel("agy", m); gid != "" {
			if g, ok := groupByID[gid]; ok {
				remRounded, resetStr = minRem(g.Primary, g.Secondary)
			}
		}
		qi := map[string]any{
			"remainingFraction": remRounded,
		}
		if resetStr != "" {
			qi["resetTime"] = resetStr
		}
		display := acct.ModelLabels[m]
		if display == "" {
			display = m
		}
		modelsMap[m] = map[string]any{
			"displayName": display,
			"quotaInfo":   qi,
		}
		qb := map[string]any{
			"modelId":           m,
			"remainingFraction": remRounded,
			"tokenType":         "REQUESTS",
		}
		if resetStr != "" {
			qb["resetTime"] = resetStr
		}
		quotaBuckets = append(quotaBuckets, qb)
	}

	makeBuckets := func(primary, secondary *quota.Window) []map[string]any {
		var out []map[string]any
		addBucket := func(winName string, w *quota.Window) {
			if w == nil {
				return
			}
			b := map[string]any{
				"window":             winName,
				"usage_fraction":     math.Round((w.UsedPercent/100.0)*1000) / 1000,
				"remaining_fraction": math.Round((w.LeftPercent/100.0)*1000) / 1000,
			}
			if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
				b["reset_time"] = w.ResetsAt.UTC().Format(time.RFC3339)
			}
			out = append(out, b)
		}
		addBucket("5h", primary)
		addBucket("7d", secondary)
		return out
	}

	groupEnabled, _ := enabledAccountQuotaGroups(cfg, acct)
	summaryGroups := []map[string]any{}
	if len(aq.Groups) > 0 {
		for _, g := range aq.Groups {
			if !groupEnabled(g.ID) {
				continue
			}
			name := g.Name
			if name == "" {
				name = g.ID
			}
			summaryGroups = append(summaryGroups, map[string]any{
				"model_group": name,
				"buckets":     makeBuckets(g.Primary, g.Secondary),
			})
		}
	} else if groupEnabled(quota.GroupGemini) {
		summaryGroups = []map[string]any{
			{
				"model_group": "Gemini Models",
				"buckets":     makeBuckets(aq.Primary, aq.Secondary),
			},
		}
	}

	projID := cliProxyProjectID(acct)
	return map[string]any{
		"cloudaicompanionProject": projID,
		"project_id":              projID,
		"models":                  modelsMap,
		"buckets":                 quotaBuckets,
		"credits":                 []any{},
		"quota_summary": map[string]any{
			"plan_tier": aq.PlanType,
			"groups":    summaryGroups,
		},
	}
}

func disabledAccountNames(cfg *config.Config) map[string]bool {
	if cfg == nil {
		return nil
	}
	var out map[string]bool
	for _, a := range cfg.Accounts {
		if !a.Enabled {
			if out == nil {
				out = make(map[string]bool)
			}
			out[a.Backend+"/"+a.Name] = true
		}
	}
	return out
}

func (s *Server) handleCLIProxyUsage(w http.ResponseWriter, r *http.Request) {
	u := s.LiveUsage()
	disabled := disabledAccountNames(s.Config())

	reqByDay := make(map[string]int, len(u.Daily14d))
	tokByDay := make(map[string]int, len(u.Daily14d))
	for _, b := range u.Daily14d {
		reqByDay[b.Label] = b.Requests
		tokByDay[b.Label] = b.Tokens
	}
	reqByHour := make(map[string]int, len(u.Hourly24h))
	tokByHour := make(map[string]int, len(u.Hourly24h))
	for _, b := range u.Hourly24h {
		reqByHour[b.Label] = b.Requests
		tokByHour[b.Label] = b.Tokens
	}

	apis := make(map[string]any, len(u.ByAccount))
	for _, ac := range u.ByAccount {
		if disabled[ac.Account] {
			continue
		}
		apis[ac.Account] = map[string]any{
			"total_requests": ac.Requests,
			"total_tokens":   ac.TotalTokens,
			"error_requests": ac.Errors,
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"failed_requests": u.ErrorRequests,
		"usage": map[string]any{
			"total_requests":   u.TotalRequests,
			"success_count":    u.SuccessRequests,
			"failure_count":    u.ErrorRequests,
			"total_tokens":     u.TotalTokens,
			"requests_by_day":  reqByDay,
			"requests_by_hour": reqByHour,
			"tokens_by_day":    tokByDay,
			"tokens_by_hour":   tokByHour,
			"apis":             apis,
		},
	})
}

func (s *Server) handleCLIProxyUsageQueue(w http.ResponseWriter, r *http.Request) {
	u := s.LiveUsage()
	disabled := disabledAccountNames(s.Config())
	limit := len(u.Recent)
	if raw := strings.TrimSpace(r.URL.Query().Get("count")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n < limit {
			limit = n
		}
	}
	items := make([]map[string]any, 0, limit)
	for _, rec := range u.Recent {
		if len(items) >= limit {
			break
		}
		if disabled[rec.Account] {
			continue
		}
		items = append(items, map[string]any{
			"timestamp":         rec.Time.UTC().Format(time.RFC3339),
			"latency_ms":        rec.DurationMs,
			"source":            rec.Account,
			"api_key":           rec.APIKey,
			"provider":          cliProxyProviderName(rec.Backend),
			"model":             rec.Model,
			"prompt_tokens":     rec.PromptTokens,
			"completion_tokens": rec.CompletionTokens,
			"total_tokens":      rec.TotalTokens,
			"status_code":       rec.Status,
		})
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCLIProxyUnknown(w http.ResponseWriter, r *http.Request) {
	if s.logs != nil {
		s.logs.Warn("compat", fmt.Sprintf("unimplemented CLIProxyAPI management path: %s %s", r.Method, r.URL.Path))
	}
	writeOpenAIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("management endpoint %s not implemented", r.URL.Path))
}

// buildGrokBillingPayload answers the Grok CLI billing request
// (cli-chat-proxy.grok.com/v1/billing?format=credits) from apx's Grok quota.
func buildGrokBillingPayload(aq quota.AccountQuota) map[string]any {
	w := aq.Primary
	if w == nil {
		w = aq.Secondary
	}
	cfg := map[string]any{}
	if w != nil {
		cfg["creditUsagePercent"] = w.UsedPercent
		period := map[string]any{"type": "USAGE_PERIOD_TYPE_UNSPECIFIED"}
		switch w.Label {
		case "Weekly":
			period["type"] = "USAGE_PERIOD_TYPE_WEEKLY"
		case "Monthly":
			period["type"] = "USAGE_PERIOD_TYPE_MONTHLY"
		}
		if w.ResetsAt != nil {
			end := w.ResetsAt.UTC()
			period["end"] = end.Format(time.RFC3339Nano)
			if w.WindowMins > 0 {
				period["start"] = end.Add(-time.Duration(w.WindowMins) * time.Minute).Format(time.RFC3339Nano)
			}
		}
		cfg["currentPeriod"] = period
	}
	return map[string]any{"config": cfg}
}
