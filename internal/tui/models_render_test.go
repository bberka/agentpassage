package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestModelsScreenLabelsEmbeddingModelsAndCountsSeparately(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	cfg.Accounts = []config.AccountConfig{
		{ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, BaseURL: "https://api.deepseek.com/v1", Models: []string{"deepseek-chat", "text-embedding-3-small"}},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, sec, reg, logs)
	app := New(srv)
	t.Cleanup(app.Close)

	app.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	plain := stripANSI(app.View())
	lines := strings.Split(plain, "\n")
	if !hasLineStarting(lines, "Models (1 enabled / 1 total, 1 embedding)") {
		t.Errorf("header did not count the embedding model separately:\n%s", plain)
	}
	found := false
	for _, l := range lines {
		if strings.Contains(l, "deepseek/text-embedding-3-small") {
			found = true
			if !strings.Contains(l, "embedding model") {
				t.Errorf("embedding row missing the label: %q", l)
			}
		}
	}
	if !found {
		t.Errorf("embedding row not found:\n%s", plain)
	}
}

func TestModelsScreenLabelsImageModelsAndCountsSeparately(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	cfg.Accounts = []config.AccountConfig{
		{ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, BaseURL: "https://api.deepseek.com/v1", Models: []string{"deepseek-chat"}},
		{ID: "comfyui-local", Name: "local", Kind: config.KindAPIKey, Backend: "comfyui", Enabled: true, BaseURL: "http://127.0.0.1:8188/v1", Models: []string{"sdxl"}},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, sec, reg, logs)
	app := New(srv)
	t.Cleanup(app.Close)

	for _, sz := range renderSizes {
		app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
		app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})

		plain := stripANSI(app.View())
		lines := strings.Split(plain, "\n")

		if len(lines) > sz.height {
			t.Errorf("%dx%d: rendered %d lines, want <= %d", sz.width, sz.height, len(lines), sz.height)
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > sz.width {
				t.Errorf("%dx%d: line %d is %d cells wide, want <= %d", sz.width, sz.height, i+1, w, sz.width)
			}
		}

		// Header must count chat models separately from image models.
		if !hasLineStarting(lines, "Models (1 enabled / 1 total, 1 image)") {
			t.Errorf("%dx%d: header did not separate chat and image counts:\n%s", sz.width, sz.height, plain)
		}

		// Image model row stays on one line; when the NOTES column fits (160x50),
		// it shows "image" on the same line.
		foundRow := false
		for _, l := range lines {
			if strings.Contains(l, "comfyui/sdxl") {
				foundRow = true
				if sz.width >= 120 && !strings.Contains(l, "image model") {
					t.Errorf("%dx%d: comfyui/sdxl row missing the 'image model' note: %q", sz.width, sz.height, l)
				}
			}
		}
		if !foundRow {
			t.Errorf("%dx%d: comfyui/sdxl row not found:\n%s", sz.width, sz.height, plain)
		}

		// The dashboard's model count agrees with the header above.
		app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
		dashboard := stripANSI(app.View())
		if !strings.Contains(dashboard, "Gateway Endpoint") {
			t.Fatalf("%dx%d: key 1 did not open the dashboard:\n%s", sz.width, sz.height, dashboard)
		}
		if !strings.Contains(dashboard, "1 models") || strings.Contains(dashboard, "2 models") {
			t.Errorf("%dx%d: dashboard does not count 1 chat model:\n%s", sz.width, sz.height, dashboard)
		}
	}
}
