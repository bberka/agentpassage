package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func newFreeTierApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, sec, reg, logs)
	app := New(srv)
	t.Cleanup(func() { app.Close() })
	app.Update(tea.WindowSizeMsg{Width: 110, Height: 60})
	app.openAddAccount()
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")}) // API Key -> provider list
	return app
}

func presetIndex(t *testing.T, app *App, id string) int {
	t.Helper()
	for i, p := range app.srv.Registry().ListPresets() {
		if p.ID == id {
			return i
		}
	}
	t.Fatalf("preset %q missing", id)
	return -1
}

// findRow returns the picker line for a preset. Names are padded to the picker's name column, so
// "OpenRouter" does not match "OpenRouter (free only)".
func findRow(view, name string) string {
	pad := fmt.Sprintf("%-22s", truncate(name, 22))
	for line := range strings.SplitSeq(view, "\n") {
		if strings.Contains(line, "> "+pad) || strings.Contains(line, "  "+pad) {
			return line
		}
	}
	return ""
}

// The picker marks free-tier rows on one line each, with the catch, and warns where prompts are used for training.
func TestAddPickerMarksFreeTierRowsAndWarnsOnTraining(t *testing.T) {
	app := newFreeTierApp(t)
	for _, p := range app.srv.Registry().ListPresets() {
		app.addListCur = presetIndex(t, app, p.ID)
		row := findRow(app.viewAddAccountModal(), p.Name)
		if row == "" {
			t.Fatalf("%s: no picker row visible", p.ID)
		}
		if p.FreeTier == nil {
			if strings.Contains(row, "Free tier") || strings.Contains(row, "Warning:") != (p.Warning != "") {
				t.Errorf("%s: paid row marked free or wrong warning: %q", p.ID, row)
			}
			continue
		}
		if !strings.Contains(row, "Free tier") {
			t.Errorf("%s: missing Free tier mark: %q", p.ID, row)
		}
		if !strings.Contains(row, p.FreeTier.Catch) {
			t.Errorf("%s: catch %q not on its row: %q", p.ID, p.FreeTier.Catch, row)
		}
		if got := strings.Contains(row, "Warning: "); got != p.FreeTier.TrainsOnPrompts {
			t.Errorf("%s: training warning shown = %v, want %v: %q", p.ID, got, p.FreeTier.TrainsOnPrompts, row)
		}
	}
}

func TestPreselectWithSuffixKeepsOnlyMatchingModels(t *testing.T) {
	fake := []string{
		"openai/gpt-4.1",
		"meta-llama/llama-3.3-70b-instruct:free",
		"deepseek/deepseek-r1:free",
		"anthropic/claude-sonnet-4",
		"free:model-without-suffix",
	}
	if got, want := preselectWithSuffix(fake, ":free"), []string{
		"meta-llama/llama-3.3-70b-instruct:free",
		"deepseek/deepseek-r1:free",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("preselectWithSuffix(:free) = %v, want %v", got, want)
	}
	if got := preselectWithSuffix(fake, ""); len(got) != len(fake) {
		t.Errorf("empty suffix should keep all %d models, got %d", len(fake), len(got))
	}
}

// Picking the OpenRouter free option pre-enables only the ":free" models from the fetched list.
func TestOpenRouterFreeOptionPreselectsOnlyFreeModels(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{
			{"id": "openai/gpt-4.1"},
			{"id": "meta-llama/llama-3.3-70b-instruct:free"},
			{"id": "anthropic/claude-sonnet-4"},
			{"id": "deepseek/deepseek-r1:free"},
		}})
	}))
	defer ts.Close()

	app := newFreeTierApp(t)
	app.addListCur = presetIndex(t, app, "openrouter-free")
	app.Update(tea.KeyMsg{Type: tea.KeyEnter}) // provider -> details
	app.addInputs[0].SetValue("free")
	app.addInputs[1].SetValue("sk-test")
	app.addInputs[2].SetValue(ts.URL + "/v1")
	_, cmd := app.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if cmd == nil || app.modelPicker == nil {
		t.Fatalf("expected model fetch after entering details")
	}
	app.Update(cmd())

	var enabled []string
	for _, m := range app.modelPicker.models {
		if app.modelPicker.enabled[m] {
			enabled = append(enabled, m)
		}
	}
	want := []string{"deepseek/deepseek-r1:free", "meta-llama/llama-3.3-70b-instruct:free"}
	if !reflect.DeepEqual(enabled, want) {
		t.Fatalf("enabled = %v, want only the :free models %v", enabled, want)
	}

	app.Update(tea.KeyMsg{Type: tea.KeyEnter}) // save
	acct := app.srv.Config().FindAccount("openrouter-free-free")
	if acct == nil {
		t.Fatalf("account not saved")
	}
	if acct.Backend != "openrouter" {
		t.Errorf("Backend = %q, want openrouter", acct.Backend)
	}
	if !reflect.DeepEqual(acct.Models, want) {
		t.Errorf("saved Models = %v, want %v", acct.Models, want)
	}
}

// Cloudflare's base URL needs the account ID: saving with the placeholder is refused, and with the ID the
// model fetch goes to that account's path on the fake upstream.
func TestCloudflareAccountIDInBaseURL(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/client/v4/accounts/acc123/ai/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "@cf/meta/llama-3.1-8b-instruct"}}})
	}))
	defer ts.Close()

	app := newFreeTierApp(t)
	app.addListCur = presetIndex(t, app, "cloudflare")
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	app.addInputs[0].SetValue("cf")
	app.addInputs[1].SetValue("cf-token")
	if !strings.Contains(app.addInputs[2].Value(), descriptors.AccountIDPlaceholder) {
		t.Fatalf("base URL should show the placeholder, got %q", app.addInputs[2].Value())
	}
	app.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if app.modelPicker != nil || app.addStep != 2 {
		t.Fatalf("placeholder base URL should block the next step (step=%d)", app.addStep)
	}

	app.addInputs[2].SetValue(ts.URL + "/client/v4/accounts/acc123/ai/v1")
	_, cmd := app.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if cmd == nil {
		t.Fatalf("expected model fetch once the account ID is in the URL")
	}
	app.Update(cmd())
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/client/v4/accounts/acc123/ai/v1/models" {
		t.Fatalf("upstream paths = %v", paths)
	}
	if app.modelPicker == nil || len(app.modelPicker.models) != 1 {
		t.Fatalf("expected the fake model list to load")
	}
}

// OpenCode Go's row is one line: its name, the Subscription tag, and the
// warning, both when it is selected and when it is not. A rule that would
// spread traffic over its accounts gets the subscription warning.
func TestAddPickerOpenCodeGoRow(t *testing.T) {
	app := newFreeTierApp(t)
	p, _ := app.srv.Registry().GetPreset("opencode-go")
	const want = "OpenCode Go             Subscription  Warning: monitored; keep failover"
	for _, cursor := range []int{presetIndex(t, app, "opencode-go"), presetIndex(t, app, "opencode-go") - 1} {
		app.addListCur = cursor
		view := app.viewAddAccountModal()
		row := findRow(view, p.Name)
		if !strings.Contains(row, want) {
			t.Errorf("cursor %d: row = %q, want it to hold %q", cursor, row, want)
		}
		if n := strings.Count(view, "monitored; keep failover"); n != 1 {
			t.Errorf("cursor %d: warning shown on %d lines, want one", cursor, n)
		}
	}

	app.addSearch.SetValue("subscription")
	got := app.filteredAddPresets()
	var ids []string
	for _, item := range got {
		ids = append(ids, item.ID)
	}
	if !slices.Equal(ids, []string{"opencode-go", "vercel-token-pass"}) {
		t.Errorf("search for subscription = %v, want [opencode-go vercel-token-pass]", ids)
	}

	cfg := app.srv.Config()
	cfg.Accounts = append(cfg.Accounts, config.AccountConfig{ID: "opencode-go-main", Name: "main",
		Kind: config.KindAPIKey, Backend: "opencode-go", Enabled: true, Models: []string{"kimi-k3"}})
	if err := app.srv.ReloadConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if !app.ruleHasSubscriptionAccounts(config.RoutingRule{Pattern: "opencode-go/*"}) {
		t.Errorf("a rule over OpenCode Go accounts is not treated as a subscription rule")
	}
}
