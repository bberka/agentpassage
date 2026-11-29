package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/descriptors"
)

// The list gives each source one row with its state and catch, and says how to start one.
func TestPrintFreeSourcesOneRowPerSource(t *testing.T) {
	rows := []descriptors.FreeSourceStatus{
		{Source: descriptors.FreeSource{ID: "opencode-go", Catch: "usage cap"}, State: descriptors.FreeStateReady},
		{Source: descriptors.FreeSource{ID: "groq", Catch: "per-model daily caps"}, State: descriptors.FreeStateNeedsKey},
	}
	var buf bytes.Buffer
	printFreeSources(&buf, rows)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "SOURCE") {
		t.Fatalf("unexpected output:\n%s", buf.String())
	}
	if !strings.Contains(lines[1], "opencode-go") || !strings.Contains(lines[1], "ready") {
		t.Errorf("row 1 = %q", lines[1])
	}
	if !strings.Contains(lines[2], "groq") || !strings.Contains(lines[2], "needs key") {
		t.Errorf("row 2 = %q", lines[2])
	}
	if !strings.Contains(buf.String(), "apx add --kind api_key --backend") {
		t.Error("missing the add hint")
	}
}

// A free model that needs a workspace setting is listed under its source with
// that setting, not printed as ready.
func TestPrintFreeSourcesListsFreeModels(t *testing.T) {
	rows := []descriptors.FreeSourceStatus{{
		Source: descriptors.FreeSource{ID: "opencode-go", Catch: "usage cap"},
		State:  descriptors.FreeStateReady,
		Models: []descriptors.FreeModelStatus{
			{ID: "beam-free", State: descriptors.FreeStateReady},
			{ID: "iceman-contributor-free", State: descriptors.FreeStateNeedsSetting, Note: descriptors.FreeGoTrainingSetting},
		},
	}}
	var buf bytes.Buffer
	printFreeSources(&buf, rows)
	out := buf.String()
	if !strings.Contains(out, "iceman-contributor-free") || !strings.Contains(out, descriptors.FreeStateNeedsSetting) {
		t.Fatalf("iceman not marked as needing a setting:\n%s", out)
	}
	if !strings.Contains(out, descriptors.FreeGoTrainingSetting) {
		t.Errorf("setting text missing:\n%s", out)
	}
	if !strings.Contains(out, "beam-free") {
		t.Errorf("ready free model missing:\n%s", out)
	}
}
