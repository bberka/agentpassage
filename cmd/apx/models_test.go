package main

import (
	"encoding/json"
	"io"
	"os"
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
