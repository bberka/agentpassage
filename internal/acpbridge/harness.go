package acpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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

const managedHarnessName = "apx-harness"
const harnessInstancesDir = "instances"
const harnessOwnerFile = ".owner.json"

// piPersistentProfileDirs are directories inside the shared Pi profile that
// hold state Pi writes while running. They must exist in the shared profile
// before an isolated instance links to them so a fresh profile still persists
// its sessions.
var piPersistentProfileDirs = []string{"sessions"}

type harnessInstanceOwner struct {
	PID int `json:"pid"`
}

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
	dirs := s.harnessDirs
	s.harnessDirs = nil
	s.loopbackMu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	for _, dir := range dirs {
		removeHarnessInstanceDir(dir)
	}
}

// removeHarnessInstanceDir removes an instance directory without following
// directory links into the shared profile. Links and junctions are unlinked
// first so their targets (including Pi sessions) are never touched.
func removeHarnessInstanceDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			info, lerr := os.Lstat(filepath.Join(dir, entry.Name()))
			if lerr == nil && info.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
	_ = os.RemoveAll(dir)
}

// ensureHarnessInstanceDir returns a per-Server isolated config directory
// under profileDir/instances so concurrent `apx acp` processes never overwrite
// each other's loopback baseUrl in the shared models.json / opencode.json.
func (s *Server) ensureHarnessInstanceDir(harness, profileDir string) (string, error) {
	s.loopbackMu.Lock()
	defer s.loopbackMu.Unlock()
	if dir, ok := s.harnessDirs[profileDir]; ok {
		if _, err := os.Stat(dir); err == nil {
			return dir, nil
		}
	}
	if harness == config.APIKeyHarnessPi {
		if err := ensurePiProfileDirs(profileDir); err != nil {
			return "", err
		}
	}
	root := filepath.Join(profileDir, harnessInstancesDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("create harness instances dir: %w", err)
	}
	cleanupStaleHarnessInstances(root)
	instanceDir, err := os.MkdirTemp(root, fmt.Sprintf("run-%d-*", os.Getpid()))
	if err != nil {
		return "", fmt.Errorf("create harness instance dir: %w", err)
	}
	if err := writeHarnessInstanceOwner(instanceDir, os.Getpid()); err != nil {
		removeHarnessInstanceDir(instanceDir)
		return "", err
	}
	if harness == config.APIKeyHarnessPi {
		if err := linkPiProfileEntries(profileDir, instanceDir); err != nil {
			removeHarnessInstanceDir(instanceDir)
			return "", fmt.Errorf("link Pi profile into harness instance: %w", err)
		}
	}
	if s.harnessDirs == nil {
		s.harnessDirs = make(map[string]string)
	}
	s.harnessDirs[profileDir] = instanceDir
	return instanceDir, nil
}

func ensurePiProfileDirs(profileDir string) error {
	for _, name := range piPersistentProfileDirs {
		dir := filepath.Join(profileDir, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create persistent Pi profile dir %s: %w", name, err)
		}
	}
	return nil
}

func writeHarnessInstanceOwner(instanceDir string, pid int) error {
	data, err := json.Marshal(harnessInstanceOwner{PID: pid})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(instanceDir, harnessOwnerFile), data, 0o600); err != nil {
		return fmt.Errorf("write harness instance owner: %w", err)
	}
	return nil
}

func readHarnessInstanceOwner(instanceDir string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(instanceDir, harnessOwnerFile))
	if err != nil {
		return 0, err
	}
	var owner harnessInstanceOwner
	if err := json.Unmarshal(raw, &owner); err != nil {
		return 0, err
	}
	if owner.PID <= 0 {
		return 0, fmt.Errorf("invalid harness instance pid %d", owner.PID)
	}
	return owner.PID, nil
}

// cleanupStaleHarnessInstances removes crashed run-* instance dirs whose owner
// PID is no longer alive. Dirs with a live PID or an unreadable owner record
// are left alone so a concurrently starting server is never deleted.
func cleanupStaleHarnessInstances(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "run-") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		pid, err := readHarnessInstanceOwner(dir)
		if err != nil || harnessProcessAlive(pid) {
			continue
		}
		removeHarnessInstanceDir(dir)
	}
}

// linkPiProfileEntries links non-config entries (sessions, auth.json,
// settings.json, etc.) from the shared Pi profile into an isolated instance
// dir so only models.json is scoped per process. Any failure is returned so a
// missing link (especially sessions) cannot silently send state to the
// disposable instance dir.
func linkPiProfileEntries(profileDir, instanceDir string) error {
	entries, err := os.ReadDir(profileDir)
	if err != nil {
		return fmt.Errorf("read shared Pi profile %s: %w", profileDir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == harnessInstancesDir || name == "models.json" || strings.HasPrefix(name, "models.json.bak") {
			continue
		}
		target := filepath.Join(profileDir, name)
		link := filepath.Join(instanceDir, name)
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			if st, serr := os.Stat(target); serr == nil {
				isDir = st.IsDir()
			}
		}
		if isDir {
			if err := createHarnessDirLink(target, link); err != nil {
				return fmt.Errorf("link shared Pi directory %s: %w", name, err)
			}
			continue
		}
		if err := os.Symlink(target, link); err == nil {
			continue
		}
		data, readErr := os.ReadFile(target)
		if readErr != nil {
			return fmt.Errorf("link shared Pi file %s: %w", name, readErr)
		}
		if writeErr := os.WriteFile(link, data, 0o600); writeErr != nil {
			return fmt.Errorf("copy shared Pi file %s: %w", name, writeErr)
		}
	}
	return nil
}

// seedIsolatedHarnessConfig copies the shared profile's harness config (if it
// exists) into the instance dir before SyncHarnessConfig merges the apx
// provider, preserving custom providers and other user settings.
func seedIsolatedHarnessConfig(harness, profileDir, instanceDir string) error {
	sharedPath := connect.HarnessManagedConfigPath(harness, profileDir)
	instancePath := connect.HarnessManagedConfigPath(harness, instanceDir)
	if sharedPath == "" || instancePath == "" {
		return nil
	}
	data, err := os.ReadFile(sharedPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read shared %s config %s: %w", harness, sharedPath, err)
	}
	if err := os.MkdirAll(filepath.Dir(instancePath), 0o700); err != nil {
		return fmt.Errorf("create isolated %s config dir: %w", harness, err)
	}
	if err := os.WriteFile(instancePath, data, 0o600); err != nil {
		return fmt.Errorf("seed isolated %s config: %w", harness, err)
	}
	return nil
}

// syncIsolatedHarness writes the `apx` provider entry into a per-Server
// config directory and returns a shallow copy of acct configured to read from it.
func (s *Server) syncIsolatedHarness(cfg *config.Config, acct config.AccountConfig, profileDir, baseURL string) (config.AccountConfig, error) {
	instanceDir, err := s.ensureHarnessInstanceDir(acct.Backend, profileDir)
	if err != nil {
		return config.AccountConfig{}, err
	}
	if err := seedIsolatedHarnessConfig(acct.Backend, profileDir, instanceDir); err != nil {
		return config.AccountConfig{}, err
	}
	cfgPath := connect.HarnessManagedConfigPath(acct.Backend, instanceDir)
	if _, err := connect.SyncHarnessConfig(connect.HarnessSyncOptions{
		Harness:    acct.Backend,
		ConfigPath: cfgPath,
		BaseURL:    baseURL + "/v1",
		APIKey:     cfg.Server.LocalKey,
		Config:     cfg,
		Models:     s.gw.Router().ListChatModels(false),
		Apply:      true,
	}); err != nil {
		return config.AccountConfig{}, err
	}
	env := maps.Clone(acct.CustomEnv)
	if env == nil {
		env = make(map[string]string)
	}
	switch acct.Backend {
	case config.APIKeyHarnessPi:
		env["PI_CODING_AGENT_DIR"] = instanceDir
	case config.APIKeyHarnessOpenCode:
		// Keep XDG_DATA_HOME pointing at the shared profile dir so sessions persist.
		env["XDG_CONFIG_HOME"] = filepath.Join(instanceDir, ".config")
	}
	acct.CustomEnv = env
	return acct, nil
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
	acct, err = s.syncIsolatedHarness(cfg, acct, profileDir, baseURL)
	if err != nil {
		s.warnHarness("could not sync managed %q config: %v", harness, err)
		return config.AccountConfig{}, "", false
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
	// sync its `apx` provider entry to our loopback gateway in a per-Server
	// config directory so concurrent `apx acp` processes don't overwrite each other.
	if !existing.UseHostProfile && (existing.Backend == config.APIKeyHarnessPi || existing.Backend == config.APIKeyHarnessOpenCode) {
		baseURL, err := s.ensureLoopback()
		if err != nil {
			s.warnHarness("could not start loopback server for harness account %q (%s): %v", existing.ID, existing.Backend, err)
			return config.AccountConfig{}, "", false
		}
		profileDir, err := config.EnsureProfileDir(s.gw.DataDir(), existing.Backend, existing.Name)
		if err != nil {
			s.warnHarness("could not prepare harness account %q (%s) profile: %v", existing.ID, existing.Backend, err)
			return config.AccountConfig{}, "", false
		}
		acct, err := s.syncIsolatedHarness(cfg, existing, profileDir, baseURL)
		if err != nil {
			s.warnHarness("could not sync harness account %q (%s) config: %v", existing.ID, existing.Backend, err)
			return config.AccountConfig{}, "", false
		}
		return acct, harnessModel, true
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
