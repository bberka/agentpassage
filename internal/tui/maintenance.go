package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/backup"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
	"github.com/bberka/agentpassage/internal/doctor"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/router"
	"github.com/bberka/agentpassage/internal/secrets"
)

type benchDoneMsg struct {
	model  string
	ttft   time.Duration
	total  time.Duration
	estTPS float64
	err    error
}

type localImportDoneMsg struct {
	hits []localImportHit
	err  error
}

type localImportHit struct {
	backend string
	name    string
	baseURL string
	models  []string
}

type explainRouteDoneMsg struct {
	ex  gateway.RouteExplanation
	err error
}

// Tests can replace these to avoid calling real services or modifying other tools' configs.
var (
	connectListTargets   = connect.ListTargets
	connectDisconnectAll = connect.DisconnectAll
)

func (a *App) openInfoModal(title, body, copyLabel, copyValue string) {
	a.infoTitle = title
	a.infoBody = body
	a.infoCopyLabel = copyLabel
	a.infoCopyValue = copyValue
	a.infoScroll = 0
	a.modal = modalInfo
}

func (a *App) updateInfoModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	lines := strings.Split(a.infoBody, "\n")
	maxScroll := max(len(lines)-1, 0)
	switch msg.String() {
	case "esc", "enter", "q":
		a.modal = modalNone
	case "j", "down":
		if a.infoScroll < maxScroll {
			a.infoScroll++
		}
	case "k", "up":
		if a.infoScroll > 0 {
			a.infoScroll--
		}
	case "c":
		if a.infoCopyValue != "" {
			a.copyToClipboard(a.infoCopyLabel, a.infoCopyValue)
		}
	}
	return a, nil
}

func (a *App) viewInfoModal() string {
	cardW := clamp(a.width-10, 56, 92)
	innerW := cardW - 4
	allLines := strings.Split(a.infoBody, "\n")
	maxVisible := max(a.height-12, 8)
	start := clamp(a.infoScroll, 0, max(len(allLines)-maxVisible, 0))
	end := min(start+maxVisible, len(allLines))

	lines := []string{
		a.styles.Title.Render(a.infoTitle),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
	}
	for _, l := range allLines[start:end] {
		lines = append(lines, truncate(l, innerW))
	}
	if len(allLines) > maxVisible {
		lines = append(lines, "", a.styles.Muted.Render(fmt.Sprintf("Lines %d-%d of %d (j/k to scroll)", start+1, end, len(allLines))))
	}
	lines = append(lines, "")
	hints := []string{a.styles.KeyHint("enter/esc", "close")}
	if a.infoCopyValue != "" {
		hints = append([]string{a.styles.KeyHint("c", "copy")}, hints...)
	}
	lines = append(lines, strings.Join(hints, "   "))
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}

func (a *App) backupTransferItems() []menuItem {
	defaultTar := filepath.Join(a.srv.DataDir(), "apx-backup.tar.gz")
	defaultTOML := filepath.Join(a.srv.DataDir(), "apx-config.toml")
	defaultSessions := filepath.Join(a.srv.DataDir(), "apx-sessions.json")
	return []menuItem{
		{label: "Backup data (lean)", run: func() tea.Cmd { return a.promptBackupData(defaultTar, false) }},
		{label: "Backup data (full)", run: func() tea.Cmd { return a.promptBackupData(defaultTar, true) }},
		{label: "Restore data", run: func() tea.Cmd { return a.promptRestoreData(defaultTar) }},
		{label: "Export config (secret-free)", run: func() tea.Cmd { return a.promptExportConfig(defaultTOML) }},
		{label: "Import config (merge)", run: func() tea.Cmd { return a.promptImportConfig(defaultTOML, true) }},
		{label: "Import config (replace)", run: func() tea.Cmd { return a.promptImportConfig(defaultTOML, false) }},
		{label: "Export sessions", run: func() tea.Cmd { return a.promptExportSessions(defaultSessions) }},
		{label: "Import sessions (keep newer)", run: func() tea.Cmd { return a.promptImportSessions(defaultSessions, false) }},
		{label: "Import sessions (overwrite)", run: func() tea.Cmd { return a.promptImportSessions(defaultSessions, true) }},
		{label: "Export env vars", subTitle: "Export Env Vars", sub: a.exportEnvItems},
		{label: "Export encrypted bundle", run: func() tea.Cmd { return a.openBundleModal(bundleModeExport) }},
		{label: "Inspect encrypted bundle", run: func() tea.Cmd { return a.openBundleModal(bundleModeInspect) }},
		{label: "Import encrypted bundle", run: func() tea.Cmd { return a.openBundleModal(bundleModeImport) }},
		{label: "Pull encrypted bundle", run: func() tea.Cmd { return a.openBundleModal(bundleModePull) }},
	}
}

func (a *App) promptBackupData(initial string, full bool) tea.Cmd {
	title := "Backup Data (lean)"
	hint := "Output .tar.gz path (keeps logins & settings, skips caches and >2MB profile files)"
	if full {
		title = "Backup Data (full)"
		hint = "Output .tar.gz path (keeps everything inside profiles/)"
	}
	return a.openEditModal(title, hint, initial, func(val string) error {
		out := strings.TrimSpace(val)
		if out == "" {
			return fmt.Errorf("output path is required")
		}
		n, links, err := backup.Create(a.srv.DataDir(), out, full, backup.KeyringSecrets(a.srv.DataDir()))
		if err != nil {
			return err
		}
		msg := fmt.Sprintf("Backed up %d file(s) to %s", n, out)
		if links > 0 {
			msg += fmt.Sprintf(" (%d symlink(s) skipped)", links)
		}
		a.setStatus(msg, false)
		return nil
	})
}

func (a *App) promptRestoreData(initial string) tea.Cmd {
	return a.openEditModal("Restore Data", "Input .tar.gz backup path (stop the apx service first)", initial, func(val string) error {
		in := strings.TrimSpace(val)
		if in == "" {
			return fmt.Errorf("backup path is required")
		}
		if _, err := os.Stat(in); err != nil {
			return err
		}
		port := config.DefaultPort
		if cfg := a.srv.Config(); cfg != nil && cfg.Server.Port > 0 {
			port = cfg.Server.Port
		}
		if backup.PortServing(port) {
			return fmt.Errorf("something is listening on 127.0.0.1:%d; stop apx service first before restoring", port)
		}
		a.askConfirm(
			"Confirm Restore",
			fmt.Sprintf("Restore %s into %s?\nFiles that differ are moved to a restore-backup folder.\nRestart apx afterwards to load the restored config.", in, a.srv.DataDir()),
			"restore",
			func() {
				n, skipped, saved, err := backup.RestoreSkipping(a.srv.DataDir(), in)
				if err != nil {
					a.setStatus("Restore failed: "+err.Error(), true)
					return
				}
				msg := fmt.Sprintf("Restored %d file(s)", n)
				if skipped > 0 {
					msg += fmt.Sprintf(" (%d skipped)", skipped)
				}
				if saved != "" {
					msg += "; replaced files in " + saved
				}
				a.setStatus(msg+" — restart apx to apply", false)
			},
		)
		return nil
	})
}

func (a *App) promptExportConfig(initial string) tea.Cmd {
	return a.openEditModal("Export Config", "Output .toml path (API key secrets are stripped)", initial, func(val string) error {
		out := strings.TrimSpace(val)
		if out == "" {
			return fmt.Errorf("output path is required")
		}
		cfg := a.srv.Config()
		sanitized := *cfg
		sanitized.Server.LocalKey = ""
		sanitized.Server.APIKeys = nil
		var buf bytes.Buffer
		if err := toml.NewEncoder(&buf).Encode(&sanitized); err != nil {
			return err
		}
		if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
			return err
		}
		a.setStatus("Exported secret-free config to "+out, false)
		return nil
	})
}

func (a *App) promptImportConfig(initial string, merge bool) tea.Cmd {
	title := "Import Config (merge)"
	hint := "Input .toml path (merges routing, model overrides, privacy & alerts; keeps keys/accounts)"
	if !merge {
		title = "Import Config (replace)"
		hint = "Input .toml path (replaces non-secret settings; API keys are preserved)"
	}
	return a.openEditModal(title, hint, initial, func(val string) error {
		in := strings.TrimSpace(val)
		if in == "" {
			return fmt.Errorf("input path is required")
		}
		raw, err := os.ReadFile(in)
		if err != nil {
			return err
		}
		var incoming config.Config
		if _, err := toml.Decode(string(raw), &incoming); err != nil {
			return fmt.Errorf("parse %s: %w", in, err)
		}
		apply := func() {
			cur := a.srv.Config()
			if merge {
				for _, r := range incoming.Routing {
					found := false
					for i := range cur.Routing {
						if cur.Routing[i].Pattern == r.Pattern && cur.Routing[i].Project == r.Project {
							cur.Routing[i] = r
							found = true
							break
						}
					}
					if !found {
						cur.Routing = append(cur.Routing, r)
					}
				}
				for _, m := range incoming.Models {
					found := false
					for i := range cur.Models {
						if cur.Models[i].ID == m.ID {
							cur.Models[i] = m
							found = true
							break
						}
					}
					if !found {
						cur.Models = append(cur.Models, m)
					}
				}
				if incoming.Privacy.Enabled {
					cur.Privacy = incoming.Privacy
				}
				if incoming.Alerts.Enabled {
					cur.Alerts = incoming.Alerts
				}
			} else {
				incoming.Server.LocalKey = cur.Server.LocalKey
				incoming.Server.APIKeys = append([]config.ClientKey(nil), cur.Server.APIKeys...)
				*cur = incoming
			}
			_ = a.srv.ReloadConfig(cur)
			a.setStatus("Imported config from "+in+" (secrets preserved)", false)
		}
		if merge {
			apply()
			return nil
		}
		a.askConfirm(
			"Replace Config",
			fmt.Sprintf("Replace current config with %s?\nExisting accounts, routing rules, and settings will be overwritten (API keys are preserved).", in),
			"replace",
			apply,
		)
		return nil
	})
}

func (a *App) promptExportSessions(initial string) tea.Cmd {
	return a.openEditModal("Export Sessions", "Output .json path (contains conversation text — keep private)", initial, func(val string) error {
		out := strings.TrimSpace(val)
		if out == "" {
			return fmt.Errorf("output path is required")
		}
		n, err := backup.ExportSessions(a.srv.DataDir(), out)
		if err != nil {
			return err
		}
		a.setStatus(fmt.Sprintf("Exported %d session(s) to %s", n, out), false)
		return nil
	})
}

func (a *App) promptImportSessions(initial string, overwrite bool) tea.Cmd {
	title := "Import Sessions (keep newer)"
	hint := "Input .json path exported by apx export-sessions"
	if overwrite {
		title = "Import Sessions (overwrite)"
	}
	return a.openEditModal(title, hint, initial, func(val string) error {
		in := strings.TrimSpace(val)
		if in == "" {
			return fmt.Errorf("input path is required")
		}
		if _, err := os.Stat(in); err != nil {
			return err
		}
		run := func() {
			added, skipped, err := backup.ImportSessions(a.srv.DataDir(), in, overwrite)
			if err != nil {
				a.setStatus("Import sessions failed: "+err.Error(), true)
				return
			}
			a.setStatus(fmt.Sprintf("Imported %d session(s), skipped %d", added, skipped), false)
		}
		if !overwrite {
			run()
			return nil
		}
		a.askConfirm(
			"Overwrite Sessions",
			fmt.Sprintf("Import %s and overwrite any existing sessions with the same ID?", in),
			"overwrite",
			run,
		)
		return nil
	})
}

func formatExportEnv(cfg *config.Config, shell, key string) string {
	baseURL := cfg.BaseURL()
	anthURL := strings.TrimSuffix(baseURL, "/v1")
	switch strings.ToLower(shell) {
	case "fish":
		return fmt.Sprintf("set -gx OPENAI_BASE_URL %q\nset -gx OPENAI_API_KEY %q\nset -gx ANTHROPIC_BASE_URL %q\nset -gx ANTHROPIC_API_KEY %q", baseURL, key, anthURL, key)
	case "powershell", "pwsh":
		return fmt.Sprintf("$env:OPENAI_BASE_URL = %q\n$env:OPENAI_API_KEY = %q\n$env:ANTHROPIC_BASE_URL = %q\n$env:ANTHROPIC_API_KEY = %q", baseURL, key, anthURL, key)
	default:
		return fmt.Sprintf("export OPENAI_BASE_URL=%q\nexport OPENAI_API_KEY=%q\nexport ANTHROPIC_BASE_URL=%q\nexport ANTHROPIC_API_KEY=%q", baseURL, key, anthURL, key)
	}
}

func (a *App) exportEnvItems() []menuItem {
	show := func(shell, label string) menuItem {
		return menuItem{
			label: label,
			run: func() tea.Cmd {
				cfg := a.srv.Config()
				maskedKey := secrets.Mask(cfg.Server.LocalKey)
				if a.revealKey {
					maskedKey = cfg.Server.LocalKey
				}
				preview := formatExportEnv(cfg, shell, maskedKey)
				real := formatExportEnv(cfg, shell, cfg.Server.LocalKey)
				a.openInfoModal("Export Env ("+shell+")", preview+"\n\nPress c to copy with your live key.", shell+" env vars", real)
				return nil
			},
		}
	}
	return []menuItem{
		show("sh", "POSIX shell (sh/bash/zsh)"),
		show("powershell", "PowerShell (pwsh)"),
		show("fish", "Fish"),
	}
}

func (a *App) benchmarkModelItems() []menuItem {
	models := a.srv.Router().ListModels(false)
	if len(models) == 0 {
		return []menuItem{{label: "No enabled models available", run: func() tea.Cmd { return nil }}}
	}
	items := make([]menuItem, 0, len(models))
	for _, m := range models {
		id := m.ID
		label := router.Label(m)
		items = append(items, menuItem{
			label: label,
			value: id,
			run: func() tea.Cmd {
				a.setStatus("Benchmarking "+id+"...", false)
				return a.runBenchCmd(id)
			},
		})
	}
	return items
}

func (a *App) runBenchCmd(model string) tea.Cmd {
	cfg := a.srv.Config()
	baseURL := fmt.Sprintf("http://%s:%d/v1/chat/completions", cfg.Server.Bind, cfg.Server.Port)
	key := cfg.Server.LocalKey
	return func() tea.Msg {
		prompt := "Reply with exactly ten words about local AI gateways."
		payload, err := json.Marshal(map[string]any{
			"model":    model,
			"stream":   true,
			"messages": []map[string]string{{"role": "user", "content": prompt}},
		})
		if err != nil {
			return benchDoneMsg{model: model, err: err}
		}
		req, err := http.NewRequest(http.MethodPost, baseURL, bytes.NewReader(payload))
		if err != nil {
			return benchDoneMsg{model: model, err: err}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		client := &http.Client{Timeout: 60 * time.Second}
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return benchDoneMsg{model: model, err: err}
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return benchDoneMsg{model: model, err: fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))}
		}
		var ttft time.Duration
		var chars int
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				break
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(data), &chunk) == nil && len(chunk.Choices) > 0 {
				if txt := chunk.Choices[0].Delta.Content; txt != "" {
					if ttft == 0 {
						ttft = time.Since(start)
					}
					chars += len(txt)
				}
			}
		}
		total := time.Since(start)
		tps := 0.0
		if total.Seconds() > 0 {
			tps = (float64(chars) / 4.0) / total.Seconds()
		}
		return benchDoneMsg{model: model, ttft: ttft, total: total, estTPS: tps}
	}
}

func (a *App) explainRouteItems() []menuItem {
	models := a.srv.Router().ListModels(false)
	if len(models) == 0 {
		return []menuItem{{label: "No enabled models available", run: func() tea.Cmd { return nil }}}
	}
	items := make([]menuItem, 0, len(models))
	for _, m := range models {
		id := m.ID
		label := router.Label(m)
		items = append(items, menuItem{
			label: label,
			value: id,
			run: func() tea.Cmd {
				return a.explainRouteCmd(id)
			},
		})
	}
	return items
}

func (a *App) explainRouteCmd(model string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ex, err := a.srv.ExplainRoute(ctx, model, "")
		return explainRouteDoneMsg{ex: ex, err: err}
	}
}

func formatRouteExplanation(ex gateway.RouteExplanation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Model:    %s\n", ex.RequestedModel)
	if ex.Error != "" {
		fmt.Fprintf(&b, "Error:    %s\n", ex.Error)
		return strings.TrimRight(b.String(), "\n")
	}
	if ex.UpstreamModel != "" {
		fmt.Fprintf(&b, "Upstream: %s\n", ex.UpstreamModel)
	}
	if ex.Backend != "" {
		fmt.Fprintf(&b, "Backend:  %s\n", ex.Backend)
	}
	rule := ex.Rule
	if rule == "" {
		rule = "(default failover)"
	}
	fmt.Fprintf(&b, "Rule:     %s (%s)\n", rule, ex.Pool.Strategy)
	if ex.Pool.QuotaGroup != "" {
		fmt.Fprintf(&b, "Quota:    %s\n", ex.Pool.QuotaGroup)
	}
	if ex.Pool.Chosen != "" {
		fmt.Fprintf(&b, "Chosen:   %s\n", ex.Pool.Chosen)
		if ex.Pool.Why != "" {
			fmt.Fprintf(&b, "Why:      %s\n", ex.Pool.Why)
		}
	} else if ex.Pool.Error != "" {
		fmt.Fprintf(&b, "Result:   %s\n", ex.Pool.Error)
	}
	if len(ex.Pool.Candidates) > 0 {
		b.WriteString("\nCandidates:\n")
		for _, c := range ex.Pool.Candidates {
			st := c.Status
			if st == "" {
				st = "—"
			}
			line := fmt.Sprintf("  %-26s  %s", c.Account, st)
			if c.QuotaUsedPct != nil {
				line += fmt.Sprintf("  (%.0f%% used)", *c.QuotaUsedPct)
			}
			if c.Reason != "" {
				line += " — " + c.Reason
			}
			b.WriteString(line + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (a *App) confirmDisableDuplicateModels() {
	cfg := a.srv.Config()
	dups := config.FindDirectDuplicates(cfg.Accounts)
	if len(dups) == 0 {
		a.setStatus("No duplicate agent models found", false)
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Disable %d enabled agent model(s) already served by direct accounts?\n\n", len(dups))
	for i, d := range dups {
		if i >= 10 {
			fmt.Fprintf(&b, "... and %d more\n", len(dups)-i)
			break
		}
		fmt.Fprintf(&b, "  %s/%s: %s (direct: %s/%s)\n", d.Backend, d.AccountName, d.Model, d.DirectBackend, d.DirectName)
	}
	a.askConfirm("Disable Duplicate Models", strings.TrimRight(b.String(), "\n"), "disable", func() {
		c := a.srv.Config()
		off := 0
		for _, d := range config.FindDirectDuplicates(c.Accounts) {
			if acct := c.FindAccount(d.AccountID); acct != nil {
				acct.SetModelEnabled(d.Model, false)
				off++
			}
		}
		_ = a.srv.ReloadConfig(c)
		a.setStatus(fmt.Sprintf("Disabled %d duplicate model(s)", off), false)
	})
}

func (a *App) importLocalServersCmd() tea.Cmd {
	a.setStatus("Scanning local model servers (Ollama, LM Studio, llama.cpp, vLLM)...", false)
	return func() tea.Msg {
		type spec struct {
			backend string
			name    string
			baseURL string
		}
		specs := []spec{
			{backend: "ollama", name: "local", baseURL: "http://127.0.0.1:11434/v1"},
			{backend: "lmstudio", name: "local", baseURL: "http://127.0.0.1:1234/v1"},
			{backend: "llamacpp", name: "local", baseURL: "http://127.0.0.1:8080/v1"},
			{backend: "vllm", name: "local", baseURL: "http://127.0.0.1:8000/v1"},
		}
		client := &http.Client{Timeout: 2 * time.Second}
		var hits []localImportHit
		for _, sp := range specs {
			resp, err := client.Get(sp.baseURL + "/models")
			if err != nil {
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				continue
			}
			var parsed struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if json.Unmarshal(body, &parsed) != nil || len(parsed.Data) == 0 {
				continue
			}
			models := make([]string, 0, len(parsed.Data))
			for _, m := range parsed.Data {
				if id := strings.TrimSpace(m.ID); id != "" {
					models = append(models, id)
				}
			}
			if len(models) > 0 {
				hits = append(hits, localImportHit{backend: sp.backend, name: sp.name, baseURL: sp.baseURL, models: models})
			}
		}
		return localImportDoneMsg{hits: hits}
	}
}

func (a *App) confirmUninstallAll() {
	var connected []connect.Target
	for _, t := range connectListTargets() {
		if t.AutoApply && t.ConfigPath != "" && t.Connected {
			connected = append(connected, t)
		}
	}
	st := serviceStatus()
	var b strings.Builder
	b.WriteString("Uninstall plan:\n")
	if len(connected) == 0 {
		b.WriteString("  - Connections: none connected\n")
	} else {
		fmt.Fprintf(&b, "  - Disconnect %d IDE/CLI(s):\n", len(connected))
		for _, t := range connected {
			fmt.Fprintf(&b, "      %s (%s)\n", t.Name, t.ConfigPath)
		}
	}
	if st.Installed || st.Running {
		fmt.Fprintf(&b, "  - Background service: stop & uninstall (%s)\n", st.Manager)
	} else {
		b.WriteString("  - Background service: not installed\n")
	}
	fmt.Fprintf(&b, "  - Config & profiles: kept at %s", a.srv.DataDir())

	a.askConfirm("Uninstall apx", b.String(), "uninstall", func() {
		results, errs := connectDisconnectAll()
		var svcErr error
		if st := serviceStatus(); st.Installed || st.Running {
			svcErr = serviceUninstall()
		}
		var lines []string
		if len(results) == 0 {
			lines = append(lines, "Connections: no connected IDEs/CLIs found.")
		} else {
			for _, r := range results {
				lines = append(lines, "Disconnected: "+r.Target.Name)
			}
		}
		for _, e := range errs {
			lines = append(lines, "Disconnect error: "+e.Error())
		}
		if svcErr != nil {
			lines = append(lines, "Service uninstall error: "+svcErr.Error())
		} else {
			lines = append(lines, "Background service: stopped/uninstalled (if present).")
		}
		lines = append(lines, "Config & profiles kept at: "+a.srv.DataDir())
		a.openInfoModal("Uninstall Complete", strings.Join(lines, "\n"), "", "")
		a.setStatus(fmt.Sprintf("Disconnected %d tool(s); service uninstall done", len(results)), len(errs) > 0 || svcErr != nil)
	})
}

func formatDoctorReport(checks []doctor.Check) (string, bool) {
	var okN, warnN, failN int
	var b strings.Builder
	for _, c := range checks {
		tag := "OK  "
		switch c.Status {
		case doctor.StatusOK:
			okN++
		case doctor.StatusWarn:
			warnN++
			tag = "WARN"
		case doctor.StatusFail:
			failN++
			tag = "FAIL"
		}
		fmt.Fprintf(&b, "[%s] %s: %s\n", tag, c.Name, c.Detail)
	}
	summary := fmt.Sprintf("Summary: %d ok, %d warn, %d fail", okN, warnN, failN)
	return summary + "\n\n" + strings.TrimRight(b.String(), "\n"), failN > 0
}
