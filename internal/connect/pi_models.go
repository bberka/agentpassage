package connect

import (
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

// piModelSpec describes the Pi models.json metadata for one model so Pi can
// trigger auto-compaction before hitting the model's context ceiling and enable
// reasoning controls for thinking-capable models.
type piModelSpec struct {
	ContextWindow int
	MaxTokens     int
	Reasoning     bool
}

const (
	defaultPiContextWindow = 128000
	defaultPiMaxTokens     = 8192
)

// buildPiModelEntry constructs a Pi models.json model object with accurate
// contextWindow, maxTokens, and reasoning fields. Explicit per-account
// ContextWindow overrides in cfg take precedence over inferred defaults.
func buildPiModelEntry(id, label string, cfg *config.Config, entry *router.ModelEntry) map[string]any {
	if label == "" {
		label = id
	}
	spec := inferPiModelSpec(id, cfg, entry)
	return map[string]any{
		"id":            id,
		"name":          label,
		"contextWindow": spec.ContextWindow,
		"maxTokens":     spec.MaxTokens,
		"reasoning":     spec.Reasoning,
	}
}

func inferPiModelSpec(id string, cfg *config.Config, entry *router.ModelEntry) piModelSpec {
	raw := id
	if entry != nil && entry.Upstream != "" {
		raw = entry.Upstream
	}
	base, tag := splitPiModelBase(raw)

	spec := defaultSpecForModel(base, tag)

	if entry != nil && len(entry.Efforts) > 0 {
		spec.Reasoning = true
	}

	if metaCtx, metaMax := accountModelMetaLimits(cfg, entry); metaCtx > 0 || metaMax > 0 {
		if metaCtx > 0 {
			spec.ContextWindow = metaCtx
		}
		if metaMax > 0 {
			spec.MaxTokens = metaMax
		}
	}

	if override := accountContextWindow(cfg, entry); override > 0 {
		spec.ContextWindow = override
	}

	if spec.ContextWindow <= 0 {
		spec.ContextWindow = defaultPiContextWindow
	}
	if spec.MaxTokens <= 0 {
		spec.MaxTokens = defaultPiMaxTokens
	}
	if spec.MaxTokens >= spec.ContextWindow {
		clamped := spec.ContextWindow / 4
		if clamped < 1024 {
			clamped = spec.ContextWindow / 2
		}
		if clamped < 1 {
			clamped = 1
		}
		spec.MaxTokens = clamped
	}
	return spec
}

// splitPiModelBase extracts the lowercased base model name after any
// provider/vendor/account path segments, plus any colon tag (e.g. ":free",
// ":thinking").
func splitPiModelBase(id string) (base, tag string) {
	s := strings.ToLower(strings.TrimSpace(id))
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.Index(s, ":"); idx >= 0 {
		tag = s[idx+1:]
		s = s[:idx]
	}
	if idx := strings.Index(s, "@"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s), strings.TrimSpace(tag)
}

func defaultSpecForModel(base, tag string) piModelSpec {
	spec := piModelSpec{
		ContextWindow: defaultPiContextWindow,
		MaxTokens:     defaultPiMaxTokens,
	}

	switch {
	case strings.HasPrefix(base, "deepseek"):
		switch {
		case strings.HasPrefix(base, "deepseek-v4.1-flash-1017"), strings.HasPrefix(base, "deepseek-v4.1-flash-1214"):
			spec.ContextWindow = 1048576
			spec.MaxTokens = 262144
			spec.Reasoning = true
		case strings.HasPrefix(base, "deepseek-v4.1-flash"):
			spec.ContextWindow = 1048576
			spec.MaxTokens = 32768
			spec.Reasoning = true
		case base == "deepseek-chat" || base == "deepseek-v3" || strings.HasPrefix(base, "deepseek-v3-"):
			spec.ContextWindow = 128000
			spec.MaxTokens = 8192
			spec.Reasoning = false
		default:
			spec.ContextWindow = 128000
			spec.MaxTokens = 16384
			spec.Reasoning = true
		}

	case strings.HasPrefix(base, "claude-"):
		spec.ContextWindow = 200000
		spec.MaxTokens = 16384
		spec.Reasoning = true

	case strings.HasPrefix(base, "gpt-6") || strings.HasPrefix(base, "gpt-5"):
		spec.ContextWindow = 272000
		spec.MaxTokens = 32768
		spec.Reasoning = true

	case strings.HasPrefix(base, "o1") || strings.HasPrefix(base, "o3") || strings.HasPrefix(base, "o4"):
		spec.ContextWindow = 200000
		spec.MaxTokens = 32768
		spec.Reasoning = true

	case strings.HasPrefix(base, "gpt-4.1"):
		spec.ContextWindow = 200000
		spec.MaxTokens = 16384
		spec.Reasoning = false

	case strings.HasPrefix(base, "gpt-4o"):
		spec.ContextWindow = 128000
		spec.MaxTokens = 16384
		spec.Reasoning = false

	case strings.HasPrefix(base, "gpt-oss"):
		spec.ContextWindow = 128000
		spec.MaxTokens = 16384
		spec.Reasoning = true

	case strings.HasPrefix(base, "gemini-"):
		spec.ContextWindow = 200000
		spec.MaxTokens = 16384
		spec.Reasoning = strings.HasPrefix(base, "gemini-2.5") ||
			strings.HasPrefix(base, "gemini-3") ||
			strings.HasPrefix(base, "gemini-4")

	case strings.HasPrefix(base, "grok-"):
		spec.ContextWindow = 200000
		spec.MaxTokens = 16384
		spec.Reasoning = strings.HasPrefix(base, "grok-4") || strings.Contains(base, "mini")

	case strings.HasPrefix(base, "qwen") || strings.HasPrefix(base, "qwq"):
		spec.ContextWindow = 128000
		spec.MaxTokens = 16384
		spec.Reasoning = strings.HasPrefix(base, "qwq") ||
			strings.HasPrefix(base, "qwen3") ||
			strings.HasPrefix(base, "qwen-3") ||
			strings.HasPrefix(base, "qwen4") ||
			strings.HasPrefix(base, "qwen-4")

	case strings.HasPrefix(base, "kimi") || strings.HasPrefix(base, "moonshot"):
		spec.ContextWindow = 128000
		spec.MaxTokens = 16384
		spec.Reasoning = strings.HasPrefix(base, "kimi-k2") || strings.HasPrefix(base, "kimi-k3")

	case strings.HasPrefix(base, "glm-"):
		spec.ContextWindow = 128000
		spec.MaxTokens = 16384
		spec.Reasoning = strings.HasPrefix(base, "glm-4.5") ||
			strings.HasPrefix(base, "glm-4.6") ||
			strings.HasPrefix(base, "glm-4.7") ||
			strings.HasPrefix(base, "glm-5")

	case strings.HasPrefix(base, "minimax"):
		spec.ContextWindow = 128000
		spec.MaxTokens = 16384
		spec.Reasoning = strings.HasPrefix(base, "minimax-m")
	}

	if strings.Contains(base, "reason") || strings.Contains(base, "thinking") || strings.Contains(tag, "thinking") {
		spec.Reasoning = true
	}

	return spec
}

// accountModelMetaLimits returns the smallest positive ContextWindow and
// MaxTokens reported in ModelMeta by the enabled backing accounts for entry.
func accountModelMetaLimits(cfg *config.Config, entry *router.ModelEntry) (minCtx, minMax int) {
	if cfg == nil || entry == nil || entry.Upstream == "" {
		return 0, 0
	}
	var ids []string
	if len(entry.AccountIDs) > 0 {
		ids = entry.AccountIDs
	} else if entry.AccountID != "" {
		ids = []string{entry.AccountID}
	}
	if len(ids) == 0 {
		return 0, 0
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	for _, a := range cfg.Accounts {
		if !a.Enabled || !wanted[a.ID] || len(a.ModelMeta) == 0 {
			continue
		}
		meta, ok := a.ModelMeta[entry.Upstream]
		if !ok {
			continue
		}
		if meta.ContextWindow > 0 && (minCtx == 0 || meta.ContextWindow < minCtx) {
			minCtx = meta.ContextWindow
		}
		if meta.MaxTokens > 0 && (minMax == 0 || meta.MaxTokens < minMax) {
			minMax = meta.MaxTokens
		}
	}
	return minCtx, minMax
}

// accountContextWindow returns the smallest positive ContextWindow configured
// on the enabled backing accounts for entry, so failover across heterogeneous
// accounts still compacts before the tightest limit.
func accountContextWindow(cfg *config.Config, entry *router.ModelEntry) int {
	if cfg == nil || entry == nil {
		return 0
	}
	var ids []string
	if len(entry.AccountIDs) > 0 {
		ids = entry.AccountIDs
	} else if entry.AccountID != "" {
		ids = []string{entry.AccountID}
	}
	if len(ids) == 0 {
		return 0
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	minWindow := 0
	for _, a := range cfg.Accounts {
		if !a.Enabled || !wanted[a.ID] || a.ContextWindow <= 0 {
			continue
		}
		if minWindow == 0 || a.ContextWindow < minWindow {
			minWindow = a.ContextWindow
		}
	}
	return minWindow
}
