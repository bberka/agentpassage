package usage

import (
	"math"
	"testing"
	"time"
)

func TestEstimateCostUSD(t *testing.T) {
	noon := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) // Friday, DeepSeek off-peak
	million := Tokens{Prompt: 100_000, Completion: 100_000}
	for _, c := range []struct {
		model string
		tok   Tokens
		at    time.Time
		want  float64
	}{
		{"claude/opus", million, noon, 2.4},
		{"agy/work/claude-sonnet-5-5-high", million, noon, 1.2},
		{"claude-haiku-4-5-20251001", million, noon, 0.6},
		// 90K of the 100K prompt came from cache.
		{"claude-opus-5-5", Tokens{Prompt: 100_000, CacheRead: 90_000}, noon, 0.058},
		{"codex/gpt-6-luna", Tokens{Prompt: 200_000}, noon, 0.02},
		{"codex/gpt-6-luna", Tokens{Prompt: 300_000}, noon, 0.06},
		{"agy/gemini-4-carbon", million, noon, 1.2},
		{"agy/gemini-4-carbon", million, noon.AddDate(0, 0, 5), 2.4},
		{"deepseek/deepseek-flash", million, noon, 0.075},
		{"deepseek/deepseek-flash", million, time.Date(2026, 11, 27, 7, 0, 0, 0, time.UTC), 0.15},
		{"opencode-go/deepseek-v4.1-flash", million, noon, 0.075},
		{"vercel-token-pass/deepseek/deepseek-v4.1-flash-1017", million, noon, 0.075},
		{"vercel-token-pass/deepseek/deepseek-v4.1-flash-1214", million, noon, 0.075},
		{"vercel-token-pass/deepseek/deepseek-v4.1-flash-1214", million, time.Date(2026, 11, 27, 7, 0, 0, 0, time.UTC), 0.15},
		{"grok/grok-4.7", Tokens{Prompt: 200_001}, noon, 0.800004},
	} {
		got, ok := EstimateCostUSD(c.model, c.tok, c.at)
		if !ok || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s %+v: got %v (%v), want %v", c.model, c.tok, got, ok, c.want)
		}
	}
	// A similar name must not borrow another model's price.
	for _, m := range []string{"grok/grok-4.7-build-fast", "agy/gpt-oss-120b-medium", "deepseek-chat", "claude-opus-9", "default"} {
		if usd, ok := EstimateCostUSD(m, million, noon); ok {
			t.Errorf("%s must be unpriced, got %v", m, usd)
		}
	}
}

// The Google preset's defaults, at the paid-tier standard text rates on
// ai.google.dev/gemini-api/docs/pricing (checked 2026-11-29). The two Flash
// models double on 2027-01-01, so the switch is pinned too.
func TestGooglePresetDefaultModelPrices(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	raised := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		model     string
		at        time.Time
		in, cache float64
		out       float64
	}{
		{"gemini-3.8-flash", now, 0.75, 0.075, 3.75},
		{"gemini-3.8-flash", raised, 1.50, 0.15, 7.50},
		{"gemini-3.6-flash", now, 0.75, 0.075, 3.75},
		{"gemini-3.6-flash", raised, 1.50, 0.15, 7.50},
		{"gemini-3.5-flash-lite", now, 0.30, 0.03, 2.50},
		{"gemini-3.1-flash-lite", now, 0.25, 0.025, 1.50},
	} {
		for _, part := range []struct {
			name string
			tok  Tokens
			want float64
		}{
			{"input", Tokens{Prompt: 1_000_000}, c.in},
			{"cache read", Tokens{Prompt: 1_000_000, CacheRead: 1_000_000}, c.cache},
			{"output", Tokens{Completion: 1_000_000}, c.out},
		} {
			got, ok := EstimateCostUSD("google/"+c.model, part.tok, c.at)
			if !ok || math.Abs(got-part.want) > 1e-9 {
				t.Errorf("%s %s on %s: got %v (%v), want %v",
					c.model, part.name, c.at.Format(time.DateOnly), got, ok, part.want)
			}
		}
	}
}

func TestTrackerSeesOtherProcessesRecords(t *testing.T) {
	dir := t.TempDir()
	daemon, acp := New(dir), New(dir)
	defer daemon.Close()
	defer acp.Close()
	acp.Record(Record{Model: "claude/sonnet", PromptTokens: 1_000_000, Status: 200})
	daemon.Record(Record{Model: "nobody/unknown-model", PromptTokens: 10, Status: 200})
	sum := daemon.Summary()
	if sum.TotalRequests != 2 || sum.UnpricedRequests != 1 || math.Abs(sum.EstimatedCostUSD-2) > 1e-9 {
		t.Fatalf("got %d requests, %d unpriced, $%v", sum.TotalRequests, sum.UnpricedRequests, sum.EstimatedCostUSD)
	}
}

func TestRequestPrice(t *testing.T) {
	for _, c := range []struct {
		model string
		want  float64
		ok    bool
	}{
		{"openai/dall-e-3", 0.04, true},
		{"dall-e-2", 0.02, true},
		{"openrouter/openai/gpt-image-1", 0.07, true},
		{"imagen-4.0-generate-001", 0.04, true},
		{"imagen-3.0-generate-002", 0.03, true},
		{"tts-1", 0.015, true},
		{"tts-1-hd", 0.03, true},
		{"gpt-4o-mini-tts", 0.015, true},
		{"whisper-1", 0.006, true},
		{"gpt-4o-transcribe", 0.006, true},
		{"gpt-4o-mini-transcribe", 0.003, true},
		{"comfyui/sdxl", 0, false}, // local model, unpriced
		{"gpt-4o", 0, false},       // chat model, priced per token only
		{"dall-e", 0, false},       // not a real family
	} {
		got, ok := requestPrice(c.model)
		if ok != c.ok || (ok && math.Abs(got-c.want) > 1e-9) {
			t.Errorf("requestPrice(%q) = %v (%v), want %v (%v)", c.model, got, ok, c.want, c.ok)
		}
	}
}
