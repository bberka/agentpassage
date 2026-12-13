package acpbridge

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

func (b *bridgeServer) handleSetConfigOption(msg rpcMsg) {
	var p struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	curModel := ""
	curEffort := ""
	curMode := b.defaultMode()
	modeChanged := false
	var switched *bridgeSession
	b.sessMu.Lock()
	if bs, ok := b.sess[p.SessionID]; ok {
		before := bs.model
		switch strings.ToLower(p.ConfigID) {
		case "thought_level", "reasoning_effort", "effort", "thinking":
			bs.effort = router.NormalizeEffort(p.Value)
		case "mode":
			bs.mode = normalizeBridgeMode(p.Value)
			bs.hostMode = true
			modeChanged = true
		default: // "model" or empty
			bs.model = b.gw.Router().ListedModelID(p.Value)
		}
		curModel = bs.model
		curEffort = bs.effort
		curMode = bs.mode
		if bs.model != before {
			switched = bs
		}
	} else if p.ConfigID == "model" || p.ConfigID == "" {
		curModel = b.gw.Router().ListedModelID(p.Value)
	} else if strings.EqualFold(p.ConfigID, "mode") {
		curMode = normalizeBridgeMode(p.Value)
		modeChanged = true
	}
	b.sessMu.Unlock()
	if modeChanged && b.gw != nil && b.gw.ACP() != nil {
		permMode, upstreamACPMode := b.resolvePromptPermissions(curMode, true)
		sid := p.SessionID
		go func() {
			modeCtx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
			defer cancel()
			b.gw.ACP().SetSessionMode(modeCtx, sid, upstreamACPMode, permMode)
		}()
	}
	configOpts := b.refreshOptions(p.SessionID, curModel, curEffort, curMode)
	b.replyOK(msg.ID, map[string]any{
		"configOptions": configOpts,
	})
	if switched != nil {
		b.prepare(switched)
	}
}

func (b *bridgeServer) handleSetMode(msg rpcMsg) {
	var p struct {
		SessionID string `json:"sessionId"`
		ModeID    string `json:"modeId"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	curModel := ""
	curEffort := ""
	curMode := normalizeBridgeMode(p.ModeID)
	b.sessMu.Lock()
	if bs, ok := b.sess[p.SessionID]; ok {
		bs.mode = curMode
		bs.hostMode = true
		curModel = bs.model
		curEffort = bs.effort
	}
	b.sessMu.Unlock()
	if b.gw != nil && b.gw.ACP() != nil {
		permMode, upstreamACPMode := b.resolvePromptPermissions(curMode, true)
		sid := p.SessionID
		go func() {
			modeCtx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
			defer cancel()
			b.gw.ACP().SetSessionMode(modeCtx, sid, upstreamACPMode, permMode)
		}()
	}
	configOpts := b.refreshOptions(p.SessionID, curModel, curEffort, curMode)
	b.notifyOptions(p.SessionID, configOpts)
	b.replyOK(msg.ID, map[string]any{})
}

func (b *bridgeServer) handleSetModel(msg rpcMsg) {
	var p struct {
		SessionID string `json:"sessionId"`
		ModelID   string `json:"modelId"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	// A host may send the old doubled ID it saved before the listed ID changed.
	p.ModelID = b.gw.Router().ListedModelID(p.ModelID)
	curModel := p.ModelID
	curEffort := ""
	curMode := b.defaultMode()
	var switched *bridgeSession
	b.sessMu.Lock()
	if bs, ok := b.sess[p.SessionID]; ok {
		if bs.model != p.ModelID {
			switched = bs
		}
		bs.model = p.ModelID
		curModel = bs.model
		curEffort = bs.effort
		curMode = bs.mode
	}
	b.sessMu.Unlock()
	configOpts := b.refreshOptions(p.SessionID, curModel, curEffort, curMode)
	b.notifyOptions(p.SessionID, configOpts)
	b.replyOK(msg.ID, map[string]any{})
	if switched != nil {
		b.prepare(switched)
	}
}

// watchConfig polls config.toml and pushes config_option_update to active
// sessions whenever the file changes on disk.
func (b *bridgeServer) watchConfig(dataDir string) {
	cfgPath := config.ConfigPath(dataDir)
	var lastMod time.Time
	if st, err := os.Stat(cfgPath); err == nil {
		lastMod = st.ModTime()
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-b.ctx.Done():
			return
		case <-ticker.C:
			st, err := os.Stat(cfgPath)
			if err != nil {
				continue
			}
			if !st.ModTime().After(lastMod) {
				continue
			}
			lastMod = st.ModTime()
			newCfg, _, err := config.Load(dataDir)
			if err != nil || newCfg == nil {
				continue
			}
			b.gw.ApplyLoadedConfig(newCfg)
			b.sessMu.Lock()
			sessions := make([]*bridgeSession, 0, len(b.sess))
			for _, bs := range b.sess {
				sessions = append(sessions, bs)
			}
			b.sessMu.Unlock()
			for _, bs := range sessions {
				b.sessMu.Lock()
				curM, curE, curMode := bs.model, bs.effort, bs.mode
				b.sessMu.Unlock()
				opts, _, _, resolvedEffort := b.buildModelOptions(curM, curE, curMode)
				b.sessMu.Lock()
				bs.effort = resolvedEffort
				b.sessMu.Unlock()
				b.notifyOptions(bs.id, opts)
			}
		}
	}
}

func (s *Server) buildModelOptions(selectedModel, selectedEffort, selectedMode string) ([]map[string]any, []map[string]any, string, string) {
	selectedModel = s.gw.Router().ListedModelID(selectedModel)
	models := s.gw.Router().ListModels(false)
	opts := make([]map[string]string, 0, len(models)+1)
	availModels := make([]map[string]any, 0, len(models)+1)
	defaultModel := ""
	hasSelected := false
	var selectedEfforts []string
	for _, m := range models {
		// Image-generation and embedding models share the catalog, but ACP's model selector is for text generation.
		if m.IsImage() || m.IsEmbedding() {
			continue
		}
		if defaultModel == "" {
			defaultModel = m.ID
		}
		if m.ID == selectedModel {
			hasSelected = true
			selectedEfforts = m.Efforts
		}
		label := router.Label(m)
		opts = append(opts, map[string]string{"value": m.ID, "name": label})
		availModels = append(availModels, modelInfo(m.ID, label, m.Efforts))
	}
	cur := selectedModel
	if cur == "" {
		cur = defaultModel
		for _, m := range models {
			if m.ID == cur {
				selectedEfforts = m.Efforts
				break
			}
		}
	} else if !hasSelected && !isImageGenerationModel(s.gw.Router().ListModels(true), cur) {
		for _, m := range s.gw.Router().ListModels(true) {
			if m.ID == cur {
				selectedEfforts = m.Efforts
				break
			}
		}
		opts = append(opts, map[string]string{"value": cur, "name": cur})
		availModels = append(availModels, modelInfo(cur, cur, selectedEfforts))
	} else if !hasSelected {
		cur = defaultModel
	}

	configOpts := []map[string]any{
		{
			"id":           "model",
			"name":         "Model",
			"category":     "model",
			"type":         "select",
			"currentValue": cur,
			"options":      opts,
		},
	}

	// Expose ACP v1 `thought_level` configOption when the selected model has effort levels.
	// Omit synthetic "default" so the host dropdown shows only real thinking levels.
	resolvedEffort := router.NormalizeEffort(selectedEffort)
	if len(selectedEfforts) > 0 {
		effortOpts := make([]map[string]string, 0, len(selectedEfforts))
		effortValid := false
		for _, eff := range selectedEfforts {
			if eff == resolvedEffort {
				effortValid = true
			}
			effortOpts = append(effortOpts, map[string]string{
				"value": eff,
				"name":  formatEffortLabel(eff),
			})
		}
		if !effortValid {
			resolvedEffort = pickDefaultEffort(selectedEfforts)
		}
		configOpts = append(configOpts, map[string]any{
			"id":           "thought_level",
			"name":         "Thinking Effort",
			"category":     "thought_level",
			"type":         "select",
			"currentValue": resolvedEffort,
			"options":      effortOpts,
		})
	} else {
		resolvedEffort = ""
	}

	// The ACP v1 `mode` configOption is only shown when [acp] expose_modes is on.
	if s.exposeModes() {
		configOpts = append(configOpts, map[string]any{
			"id":           "mode",
			"name":         "Mode",
			"category":     "mode",
			"type":         "select",
			"currentValue": normalizeBridgeMode(selectedMode),
			"options":      bridgeModeOptions(),
		})
	}

	return configOpts, availModels, cur, resolvedEffort
}

// modelInfo is one availableModels entry. ACP sends the thought_level option
// for the selected model only, so `_meta` carries each model's own levels for
// hosts that list them before a model is selected (T3 Code reads these keys).
func modelInfo(id, name string, efforts []string) map[string]any {
	info := map[string]any{"modelId": id, "name": name}
	if len(efforts) == 0 {
		info["_meta"] = map[string]any{"supportsReasoningEffort": false}
		return info
	}
	levels := make([]map[string]string, 0, len(efforts))
	for _, eff := range efforts {
		levels = append(levels, map[string]string{"value": eff, "label": formatEffortLabel(eff)})
	}
	info["_meta"] = map[string]any{
		"supportsReasoningEffort": true,
		"reasoningEfforts":        levels,
		"reasoningEffort":         pickDefaultEffort(efforts),
	}
	return info
}

func isImageGenerationModel(models []router.ModelEntry, id string) bool {
	for _, m := range models {
		if m.ID == id && (m.IsImage() || m.IsEmbedding()) {
			return true
		}
	}
	return false
}

// refreshOptions rebuilds a session's config options and stores the effort they
// resolve to.
func (s *Server) refreshOptions(sessionID, model, effort, mode string) []map[string]any {
	configOpts, _, _, resolvedEffort := s.buildModelOptions(model, effort, mode)
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if bs, ok := s.sess[sessionID]; ok {
		bs.effort = resolvedEffort
	}
	return configOpts
}

// exposeModes reports whether apx shows its own Mode menu to the ACP host.
func (s *Server) exposeModes() bool {
	if s.gw == nil {
		return false
	}
	cfg := s.gw.Config()
	return cfg != nil && cfg.ACP.ExposeModes
}

func (s *Server) hostTools() bool {
	if s.gw == nil {
		return false
	}
	cfg := s.gw.Config()
	return cfg != nil && !cfg.ACP.DisableHostMCP
}

// defaultMode is the mode a session starts in. With modes hidden it is
// "default", which is not sent to the agent: until the host sets a mode, each
// account's permission_mode decides how permission requests are answered.
func (s *Server) defaultMode() string {
	if s.exposeModes() {
		return "auto"
	}
	return "default"
}

func pickDefaultEffort(efforts []string) string {
	for _, pref := range []string{"medium", "high"} {
		for _, e := range efforts {
			if e == pref {
				return e
			}
		}
	}
	if len(efforts) > 0 {
		return efforts[0]
	}
	return ""
}

func formatEffortLabel(eff string) string {
	switch eff {
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra High"
	case "max":
		return "Max"
	case "ultra":
		return "Ultra"
	case "persistent":
		return "Persistent"
	default:
		return eff
	}
}

func normalizeBridgeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "default", "approval-required", "manual":
		return "default"
	case "acceptedits", "accept-edits", "auto-accept-edits":
		return "acceptEdits"
	case "bypasspermissions", "bypass", "full-access", "full_access":
		return "bypassPermissions"
	case "plan":
		return "plan"
	case "auto", "":
		return "auto"
	default:
		return strings.TrimSpace(raw)
	}
}

func bridgeModeToPermission(mode string) string {
	switch normalizeBridgeMode(mode) {
	case "bypassPermissions", "auto":
		return config.PermAutoApprove
	case "acceptEdits", "default":
		return config.PermAsk
	case "plan":
		return config.PermDeny
	default:
		return ""
	}
}

func bridgeAvailableModes() []map[string]string {
	return []map[string]string{
		{"id": "default", "name": "Manual", "description": "Forward permission prompts to host"},
		{"id": "acceptEdits", "name": "Accept edits", "description": "Auto-approve file edits"},
		{"id": "auto", "name": "Auto", "description": "Auto-approve tool permissions"},
		{"id": "bypassPermissions", "name": "Full access", "description": "Auto-approve all permissions"},
		{"id": "plan", "name": "Plan", "description": "Read-only planning mode"},
	}
}

func bridgeModeOptions() []map[string]string {
	return []map[string]string{
		{"value": "default", "name": "Manual"},
		{"value": "acceptEdits", "name": "Accept edits"},
		{"value": "auto", "name": "Auto"},
		{"value": "bypassPermissions", "name": "Full access"},
		{"value": "plan", "name": "Plan"},
	}
}
