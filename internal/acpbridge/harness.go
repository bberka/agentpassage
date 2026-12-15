package acpbridge

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
)

const managedHarnessName = "_apx-harness"

// ensureLoopback starts an ephemeral 127.0.0.1:0 HTTP listener serving the
// gateway's own /v1 handler so managed ACP harnesses can call back into apx
// even when no background daemon is running.
func (s *Server) ensureLoopback() (string, error) {
	s.loopbackMu.Lock()
	defer s.loopbackMu.Unlock()
	if s.loopbackURL != "" {
		return s.loopbackURL, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen loopback for API-key harness: %w", err)
	}
	srv := &http.Server{Handler: s.gw.Handler()}
	s.loopbackSrv = srv
	s.loopbackURL = "http://" + ln.Addr().String()
	go func() {
		_ = srv.Serve(ln)
	}()
	return s.loopbackURL, nil
}

func (s *Server) closeLoopback() {
	s.loopbackMu.Lock()
	srv := s.loopbackSrv
	s.loopbackSrv = nil
	s.loopbackURL = ""
	s.loopbackMu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// resolveAPIKeyHarness resolves whether an api_key-only model should run inside
// an external ACP harness (managed Pi/OpenCode, system/custom install, or an
// existing ACP account) instead of apx's minimal built-in tool loop.
func (s *Server) resolveAPIKeyHarness(reqModel, hostPermMode string) (config.AccountConfig, string, bool) {
	cfg := s.gw.Config()
	if cfg == nil {
		return config.AccountConfig{}, "", false
	}

	// Find primary candidate API-key account to check per-account override.
	var primary *config.AccountConfig
	if plan, err := s.gw.Router().Resolve(reqModel); err == nil && plan != nil && len(plan.CandidateIDs) > 0 {
		for i := range cfg.Accounts {
			if cfg.Accounts[i].ID == plan.CandidateIDs[0] {
				primary = &cfg.Accounts[i]
				break
			}
		}
	}

	listedModel := s.gw.Router().ListedModelID(reqModel)
	if listedModel == "" {
		listedModel = reqModel
	}
	harnessModel := "apx/" + listedModel

	override := ""
	if primary != nil {
		override = strings.TrimSpace(primary.ACPHarness)
	}

	// 1. Per-account override takes precedence over global ACP settings.
	if override != "" {
		low := strings.ToLower(override)
		switch {
		case low == config.APIKeyHarnessBuiltin:
			return config.AccountConfig{}, "", false
		case low == config.APIKeyHarnessPi || low == config.APIKeyHarnessOpenCode:
			return s.prepareManagedHarness(cfg, low, reqModel, harnessModel, hostPermMode)
		case strings.HasPrefix(low, "system:"):
			h := strings.TrimPrefix(low, "system:")
			if h == config.APIKeyHarnessPi || h == config.APIKeyHarnessOpenCode {
				return s.prepareSystemHarness(cfg, h, reqModel, harnessModel, hostPermMode)
			}
		default:
			if existing, ok := findACPAccount(cfg, override); ok {
				return s.prepareExistingHarness(cfg, existing, harnessModel)
			}
			s.warnHarness("configured per-account harness %q not found; falling back to built-in loop", override)
			return config.AccountConfig{}, "", false
		}
	}

	// WebChat accounts default to apx's lean built-in tool loop (with AGENTS.md
	// + ls workspace bootstrap and MCP tools) unless explicitly overridden above.
	if primary != nil && primary.Kind == config.KindWebChat {
		return config.AccountConfig{}, "", false
	}

	// 2. Global ACP harness setting.
	if cfg.ACP.APIKeyHarnessAccount != "" {
		if existing, ok := findACPAccount(cfg, cfg.ACP.APIKeyHarnessAccount); ok {
			return s.prepareExistingHarness(cfg, existing, harnessModel)
		}
		s.warnHarness("configured global harness account %q not found; falling back to built-in loop", cfg.ACP.APIKeyHarnessAccount)
		return config.AccountConfig{}, "", false
	}

	harness := strings.ToLower(strings.TrimSpace(cfg.ACP.APIKeyHarness))
	if harness == "" || harness == config.APIKeyHarnessBuiltin {
		return config.AccountConfig{}, "", false
	}
	if harness != config.APIKeyHarnessPi && harness != config.APIKeyHarnessOpenCode {
		return config.AccountConfig{}, "", false
	}

	switch strings.ToLower(strings.TrimSpace(cfg.ACP.APIKeyHarnessMode)) {
	case config.APIKeyHarnessModeSystem:
		return s.prepareSystemHarness(cfg, harness, reqModel, harnessModel, hostPermMode)
	case config.APIKeyHarnessModeCustom:
		return s.prepareCustomHarness(cfg, harness, reqModel, harnessModel, hostPermMode)
	default:
		return s.prepareManagedHarness(cfg, harness, reqModel, harnessModel, hostPermMode)
	}
}

func (s *Server) prepareManagedHarness(cfg *config.Config, harness, reqModel, harnessModel, hostPermMode string) (config.AccountConfig, string, bool) {
	if !s.harnessBinaryAvailable(harness, nil) {
		s.warnHarness("API-key harness %q not found on PATH; falling back to built-in loop", harness)
		return config.AccountConfig{}, "", false
	}
	baseURL, err := s.ensureLoopback()
	if err != nil {
		s.warnHarness("could not start loopback server for %q harness: %v", harness, err)
		return config.AccountConfig{}, "", false
	}
	profileDir, err := config.EnsureProfileDir(s.gw.DataDir(), harness, managedHarnessName)
	if err != nil {
		s.warnHarness("could not prepare managed %q profile: %v", harness, err)
		return config.AccountConfig{}, "", false
	}
	cfgPath := connect.HarnessManagedConfigPath(harness, profileDir)
	if _, err := connect.SyncHarnessConfig(connect.HarnessSyncOptions{
		Harness:    harness,
		ConfigPath: cfgPath,
		BaseURL:    baseURL + "/v1",
		APIKey:     cfg.Server.LocalKey,
		Config:     cfg,
		Models:     s.gw.Router().ListChatModels(false),
		Apply:      true,
	}); err != nil {
		s.warnHarness("could not sync managed %q config: %v", harness, err)
		return config.AccountConfig{}, "", false
	}
	permMode := s.apiKeyPermMode(reqModel, hostPermMode)
	acct := config.AccountConfig{
		ID:                     managedHarnessName + "-" + harness,
		Name:                   managedHarnessName,
		Kind:                   config.KindACP,
		Backend:                harness,
		Enabled:                true,
		PermissionMode:         permMode,
		PermissionModeExplicit: hostPermMode != "" || permMode != config.PermAsk,
		MaxConcurrency:         8,
	}
	return acct, harnessModel, true
}

func (s *Server) prepareSystemHarness(cfg *config.Config, harness, reqModel, harnessModel, hostPermMode string) (config.AccountConfig, string, bool) {
	if !s.harnessBinaryAvailable(harness, nil) {
		s.warnHarness("system API-key harness %q not found on PATH; falling back to built-in loop", harness)
		return config.AccountConfig{}, "", false
	}
	permMode := s.apiKeyPermMode(reqModel, hostPermMode)
	acct := config.AccountConfig{
		ID:                     managedHarnessName + "-system-" + harness,
		Name:                   managedHarnessName + "-system",
		Kind:                   config.KindACP,
		Backend:                harness,
		Enabled:                true,
		UseHostProfile:         true,
		PermissionMode:         permMode,
		PermissionModeExplicit: hostPermMode != "" || permMode != config.PermAsk,
		MaxConcurrency:         8,
	}
	return acct, harnessModel, true
}

func (s *Server) prepareCustomHarness(cfg *config.Config, harness, reqModel, harnessModel, hostPermMode string) (config.AccountConfig, string, bool) {
	customCmd := strings.Fields(strings.TrimSpace(cfg.ACP.APIKeyHarnessCommand))
	if !s.harnessBinaryAvailable(harness, customCmd) {
		s.warnHarness("custom API-key harness %q command not found; falling back to built-in loop", harness)
		return config.AccountConfig{}, "", false
	}
	customEnv := map[string]string{}
	if dir := strings.TrimSpace(cfg.ACP.APIKeyHarnessDir); dir != "" {
		switch harness {
		case config.APIKeyHarnessPi:
			customEnv["PI_CODING_AGENT_DIR"] = dir
		case config.APIKeyHarnessOpenCode:
			cfgDir := dir
			if strings.EqualFold(filepath.Base(dir), "opencode") {
				cfgDir = filepath.Dir(dir)
			}
			customEnv["XDG_CONFIG_HOME"] = cfgDir
		}
	}
	permMode := s.apiKeyPermMode(reqModel, hostPermMode)
	acct := config.AccountConfig{
		ID:                     managedHarnessName + "-custom-" + harness,
		Name:                   managedHarnessName + "-custom",
		Kind:                   config.KindACP,
		Backend:                harness,
		Enabled:                true,
		UseHostProfile:         true,
		CustomCommand:          customCmd,
		CustomEnv:              customEnv,
		PermissionMode:         permMode,
		PermissionModeExplicit: hostPermMode != "" || permMode != config.PermAsk,
		MaxConcurrency:         8,
	}
	return acct, harnessModel, true
}

func (s *Server) prepareExistingHarness(cfg *config.Config, existing config.AccountConfig, harnessModel string) (config.AccountConfig, string, bool) {
	if !s.harnessBinaryAvailable(existing.Backend, existing.CustomCommand) {
		s.warnHarness("harness account %q (%s) binary not found; falling back to built-in loop", existing.ID, existing.Backend)
		return config.AccountConfig{}, "", false
	}
	// If the existing account is an isolated apx profile for pi or opencode,
	// sync its `apx` provider entry to our loopback gateway so it can serve API-key models.
	if !existing.UseHostProfile && (existing.Backend == config.APIKeyHarnessPi || existing.Backend == config.APIKeyHarnessOpenCode) {
		if baseURL, err := s.ensureLoopback(); err == nil {
			if profileDir, err := config.EnsureProfileDir(s.gw.DataDir(), existing.Backend, existing.Name); err == nil {
				_, _ = connect.SyncHarnessConfig(connect.HarnessSyncOptions{
					Harness:    existing.Backend,
					ConfigPath: connect.HarnessManagedConfigPath(existing.Backend, profileDir),
					BaseURL:    baseURL + "/v1",
					APIKey:     cfg.Server.LocalKey,
					Config:     cfg,
					Models:     s.gw.Router().ListChatModels(false),
					Apply:      true,
				})
			}
		}
	}
	return existing, harnessModel, true
}

func (s *Server) harnessBinaryAvailable(harness string, customCmd []string) bool {
	if len(customCmd) > 0 {
		bin := customCmd[0]
		if filepath.IsAbs(bin) {
			_, err := os.Stat(bin)
			return err == nil
		}
		_, err := exec.LookPath(bin)
		return err == nil
	}
	reg := s.gw.Registry()
	if reg == nil {
		return false
	}
	desc, ok := reg.GetACP(harness)
	if !ok {
		return false
	}
	if desc.Detect != "" {
		if _, err := exec.LookPath(desc.Detect); err == nil {
			return true
		}
	}
	if len(desc.Command) > 0 && desc.Command[0] != "" {
		if _, err := exec.LookPath(desc.Command[0]); err == nil {
			return true
		}
	}
	return false
}

func findACPAccount(cfg *config.Config, ref string) (config.AccountConfig, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return config.AccountConfig{}, false
	}
	for _, a := range cfg.Accounts {
		if !a.Enabled || a.Kind != config.KindACP {
			continue
		}
		if a.ID == ref || strings.EqualFold(a.Backend+"/"+a.Name, ref) {
			return a, true
		}
	}
	return config.AccountConfig{}, false
}

func (s *Server) warnHarness(format string, args ...any) {
	if logs := s.gw.Logs(); logs != nil {
		logs.Warn("acp", fmt.Sprintf(format, args...))
	}
}
