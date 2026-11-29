package main

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestCmdModelsMarksImageModelsAndSeparatesCounts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "comfyui-local",
			Name:    "local",
			Kind:    config.KindAPIKey,
			Backend: "comfyui",
			Enabled: true,
			Models:  []string{"sdxl"},
		},
		{
			ID:      "openai-main",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "openai",
			Enabled: true,
			Models:  []string{"gpt-4o", "dall-e-3"},
		},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := cmdModels([]string{"list"})
	_ = w.Close()
	os.Stdout = oldStdout
	outBytes, _ := io.ReadAll(r)
	_ = r.Close()

	if runErr != nil {
		t.Fatalf("cmdModels(list): %v", runErr)
	}
	out := string(outBytes)
	if !strings.Contains(out, "comfyui/local (1 image enabled / 1 image total):") {
		t.Errorf("missing image-only account header:\n%s", out)
	}
	if !strings.Contains(out, "[enabled ] sdxl (image model)") {
		t.Errorf("missing image label on sdxl:\n%s", out)
	}
	if !strings.Contains(out, "openai/main (1 enabled / 1 total, 1 image):") {
		t.Errorf("mixed account did not separate chat and image counts:\n%s", out)
	}
	if !strings.Contains(out, "[enabled ] dall-e-3 (image model)") {
		t.Errorf("missing image label on dall-e-3:\n%s", out)
	}
	if strings.Contains(out, "gpt-4o (image model)") {
		t.Errorf("chat model gpt-4o should not be labeled image:\n%s", out)
	}
}

func TestCmdModelsAndListLabelEmbeddingModels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "deepseek-main",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "deepseek",
			Enabled: true,
			Models:  []string{"deepseek-chat", "text-embedding-3-small"},
		},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	capture := func(fn func() error) string {
		t.Helper()
		old := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		runErr := fn()
		_ = w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		_ = r.Close()
		if runErr != nil {
			t.Fatalf("command: %v", runErr)
		}
		return string(out)
	}

	modelsOut := capture(func() error { return cmdModels([]string{"list"}) })
	if !strings.Contains(modelsOut, "deepseek/main (1 enabled / 1 total, 1 embedding):") {
		t.Errorf("cmdModels did not separate the embedding count:\n%s", modelsOut)
	}
	if !strings.Contains(modelsOut, "[enabled ] text-embedding-3-small (embedding model)") {
		t.Errorf("cmdModels missing the embedding label:\n%s", modelsOut)
	}
	if strings.Contains(modelsOut, "deepseek-chat (embedding model)") {
		t.Errorf("chat model labeled embedding:\n%s", modelsOut)
	}

	listOut := capture(func() error { return cmdList(nil) })
	if !strings.Contains(listOut, "Models (1, 1 embedding):") {
		t.Errorf("cmdList did not separate the embedding count:\n%s", listOut)
	}
	if !strings.Contains(listOut, "deepseek/text-embedding-3-small") || !strings.Contains(listOut, "embedding model") {
		t.Errorf("cmdList missing the embedding label:\n%s", listOut)
	}
}

func TestCmdModelsDuplicatesPreviewDoesNotChangeConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "opencode-main", Name: "main", Kind: config.KindACP, Backend: "opencode", Enabled: true,
			Models: []string{"opencode/beam-free", "ollama/dolphin-llama3:8b"}},
		{ID: "ollama-local", Name: "local", Kind: config.KindAPIKey, Backend: "ollama", Enabled: true,
			Models: []string{"dolphin-llama3:8b"}},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		if err := cmdModels([]string{"duplicates"}); err != nil {
			t.Fatalf("cmdModels(duplicates): %v", err)
		}
	})
	if !strings.Contains(out, "opencode/main: ollama/dolphin-llama3:8b  (direct: ollama/local)") {
		t.Errorf("preview missing the duplicate line:\n%s", out)
	}
	if strings.Contains(out, "opencode/beam-free") {
		t.Errorf("preview must not list the non-duplicate model:\n%s", out)
	}

	saved, _, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	acct := saved.FindAccount("opencode-main")
	if acct == nil || !slices.Contains(acct.Models, "ollama/dolphin-llama3:8b") {
		t.Fatalf("preview must not change the config: %+v", acct)
	}
}

func TestCmdModelsDuplicatesYesSwitchesDuplicatesOff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "opencode-main", Name: "main", Kind: config.KindACP, Backend: "opencode", Enabled: true,
			Models: []string{"opencode/beam-free", "ollama/dolphin-llama3:8b"}},
		{ID: "ollama-local", Name: "local", Kind: config.KindAPIKey, Backend: "ollama", Enabled: true,
			Models: []string{"dolphin-llama3:8b"}},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		if err := cmdModels([]string{"duplicates", "--yes"}); err != nil {
			t.Fatalf("cmdModels(duplicates --yes): %v", err)
		}
	})
	if !strings.Contains(out, "Switched off 1 duplicate model(s)") {
		t.Errorf("missing switch-off confirmation:\n%s", out)
	}

	saved, _, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	acct := saved.FindAccount("opencode-main")
	if acct == nil {
		t.Fatal("opencode-main missing from saved config")
	}
	if slices.Contains(acct.Models, "ollama/dolphin-llama3:8b") {
		t.Errorf("duplicate still enabled: Models=%v", acct.Models)
	}
	if !slices.Contains(acct.DisabledModels, "ollama/dolphin-llama3:8b") {
		t.Errorf("duplicate not recorded in DisabledModels: %v", acct.DisabledModels)
	}
	if !slices.Contains(acct.Models, "opencode/beam-free") {
		t.Errorf("non-duplicate must stay on: Models=%v", acct.Models)
	}
	if !slices.Contains(saved.FindAccount("ollama-local").Models, "dolphin-llama3:8b") {
		t.Errorf("direct account must keep serving its model: %+v", saved.FindAccount("ollama-local"))
	}

	// Once switched off, a second run finds nothing to do.
	out = captureStdout(t, func() {
		if err := cmdModels([]string{"duplicates"}); err != nil {
			t.Fatalf("cmdModels(duplicates): %v", err)
		}
	})
	if !strings.Contains(out, "No enabled agent model is also served by a direct account.") {
		t.Errorf("second run should find no duplicates:\n%s", out)
	}
}

func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	run()
	_ = w.Close()
	os.Stdout = oldStdout
	outBytes, _ := io.ReadAll(r)
	_ = r.Close()
	return string(outBytes)
}

func TestCmdStatusCountsChatModelsOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "comfyui-local", Name: "local", Kind: config.KindAPIKey, Backend: "comfyui", Enabled: true, Models: []string{"sdxl"}},
		{ID: "openai-main", Name: "main", Kind: config.KindAPIKey, Backend: "openai", Enabled: true, Models: []string{"gpt-4o", "dall-e-3"}},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := cmdStatus([]string{"--json"})
	_ = w.Close()
	os.Stdout = oldStdout
	out, _ := io.ReadAll(r)
	_ = r.Close()
	if runErr != nil {
		t.Fatalf("cmdStatus: %v", runErr)
	}
	var status map[string]any
	if err := json.Unmarshal(out, &status); err != nil {
		t.Fatalf("status is not JSON: %v\n%s", err, out)
	}
	if status["models_count"] != float64(1) {
		t.Errorf("models_count = %v, want 1 (gpt-4o only)", status["models_count"])
	}
}
