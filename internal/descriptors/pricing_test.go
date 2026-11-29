package descriptors

import (
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/usage"
)

// A default model with no price entry makes its usage show as unpriced. The
// Google defaults were that gap once, so pin the two lists together.
func TestGooglePresetDefaultsHavePrices(t *testing.T) {
	p := presetByID(t, "google")
	if len(p.DefaultModels) == 0 {
		t.Fatal("google preset has no default models")
	}
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, m := range p.DefaultModels {
		if _, ok := usage.EstimateCostUSD(m, usage.Tokens{Prompt: 1}, at); !ok {
			t.Errorf("%s has no entry in internal/usage/pricing.go", m)
		}
	}
}
