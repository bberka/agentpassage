// Package plugins discovers host Claude and Codex plugins and shares approved
// ones into isolated account profiles.
package plugins

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Plugin describes one host plugin discovered for an agent.
type Plugin struct {
	Agent       string
	Name        string
	Path        string
	Version     string
	Summary     string
	Fingerprint string
	installed   bool            // Claude installed_plugins.json entry
	rawEntry    json.RawMessage // original entry from Claude installed_plugins.json
	cacheRel    string          // Codex cache relative path: <marketplace>/<plugin>/<version>
}

// Supported reports whether agent has host plugin discovery and sharing.
func Supported(agent string) bool {
	return agent == "claude" || agent == "codex"
}

func fingerprint(agent, name, path, version string) string {
	data, _ := json.Marshal([]string{agent, name, path, version})
	return fmt.Sprintf("%x", sha256.Sum256(data))[:16]
}

// Discover returns the host plugins found for agent ("claude" or "codex").
// Unsupported agents return nil, nil.
func Discover(home, agent string) ([]Plugin, error) {
	if home == "" || !Supported(agent) {
		return nil, nil
	}
	switch agent {
	case "claude":
		return discoverClaude(home)
	case "codex":
		return discoverCodex(home)
	default:
		return nil, nil
	}
}

func discoverClaude(home string) ([]Plugin, error) {
	root := filepath.Join(home, ".claude", "plugins")
	var out []Plugin
	seen := make(map[string]bool)

	installed, err := readClaudeInstalled(filepath.Join(root, "installed_plugins.json"))
	if err != nil {
		return nil, err
	}
	for _, p := range installed {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, p)
	}

	direct, err := discoverDirectDirs(root, "claude", ".claude-plugin")
	if err != nil {
		return nil, err
	}
	for _, p := range direct {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, p)
	}

	slices.SortStableFunc(out, func(a, b Plugin) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

type claudeInstalledFile struct {
	Version int                        `json:"version"`
	Plugins map[string]json.RawMessage `json:"plugins"`
}

type claudeInstalledEntry struct {
	Scope       string `json:"scope"`
	InstallPath string `json:"installPath"`
	Version     string `json:"version"`
}

func readClaudeInstalled(path string) ([]Plugin, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file claudeInstalledFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s is not valid", path)
	}
	var out []Plugin
	for name, raw := range file.Plugins {
		entry, ok := pickClaudeEntry(raw)
		if !ok || entry.InstallPath == "" {
			continue
		}
		if _, err := os.Stat(entry.InstallPath); err != nil {
			continue
		}
		summary := entry.Version
		if summary == "" {
			summary = "installed"
		}
		out = append(out, Plugin{
			Agent:       "claude",
			Name:        name,
			Path:        entry.InstallPath,
			Version:     entry.Version,
			Summary:     summary,
			Fingerprint: fingerprint("claude", name, entry.InstallPath, entry.Version),
			installed:   true,
			rawEntry:    raw,
		})
	}
	return out, nil
}

func pickClaudeEntry(raw json.RawMessage) (claudeInstalledEntry, bool) {
	var list []claudeInstalledEntry
	if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
		for _, e := range list {
			if e.Scope == "" || e.Scope == "user" {
				return e, true
			}
		}
		return list[0], true
	}
	var single claudeInstalledEntry
	if err := json.Unmarshal(raw, &single); err == nil && single.InstallPath != "" {
		return single, true
	}
	return claudeInstalledEntry{}, false
}

func discoverCodex(home string) ([]Plugin, error) {
	root := filepath.Join(home, ".codex", "plugins")
	var out []Plugin
	seen := make(map[string]bool)

	cached, err := discoverCodexCache(filepath.Join(root, "cache"))
	if err != nil {
		return nil, err
	}
	for _, p := range cached {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, p)
	}

	direct, err := discoverDirectDirs(root, "codex", ".codex-plugin")
	if err != nil {
		return nil, err
	}
	for _, p := range direct {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, p)
	}

	slices.SortStableFunc(out, func(a, b Plugin) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func discoverCodexCache(cacheRoot string) ([]Plugin, error) {
	marketplaces, err := os.ReadDir(cacheRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Plugin
	for _, mkt := range marketplaces {
		if !mkt.IsDir() || strings.HasPrefix(mkt.Name(), ".") {
			continue
		}
		mktDir := filepath.Join(cacheRoot, mkt.Name())
		plugDirs, err := os.ReadDir(mktDir)
		if err != nil {
			continue
		}
		for _, pd := range plugDirs {
			if !pd.IsDir() || strings.HasPrefix(pd.Name(), ".") {
				continue
			}
			verDir := filepath.Join(mktDir, pd.Name())
			versions, err := os.ReadDir(verDir)
			if err != nil {
				continue
			}
			var verNames []string
			for _, v := range versions {
				if v.IsDir() && !strings.HasPrefix(v.Name(), ".") {
					verNames = append(verNames, v.Name())
				}
			}
			if len(verNames) == 0 {
				continue
			}
			slices.Sort(verNames)
			ver := verNames[len(verNames)-1]
			name := pd.Name() + "@" + mkt.Name()
			fullPath := filepath.Join(verDir, ver)
			out = append(out, Plugin{
				Agent:       "codex",
				Name:        name,
				Path:        fullPath,
				Version:     ver,
				Summary:     ver,
				Fingerprint: fingerprint("codex", name, fullPath, ver),
				cacheRel:    filepath.Join(mkt.Name(), pd.Name(), ver),
			})
		}
	}
	return out, nil
}

func discoverDirectDirs(root, agent, manifestDir string) ([]Plugin, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Plugin
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || name == "cache" || name == "marketplaces" {
			continue
		}
		full := filepath.Join(root, name)
		info, err := os.Stat(full)
		if err != nil || !info.IsDir() {
			continue
		}
		if !hasPluginManifest(full, manifestDir) {
			continue
		}
		ver := readManifestVersion(full, manifestDir)
		summary := ver
		if summary == "" {
			summary = "local"
		}
		out = append(out, Plugin{
			Agent:       agent,
			Name:        name,
			Path:        full,
			Version:     ver,
			Summary:     summary,
			Fingerprint: fingerprint(agent, name, full, ver),
		})
	}
	return out, nil
}

func hasPluginManifest(dir, manifestDir string) bool {
	for _, rel := range []string{filepath.Join(manifestDir, "plugin.json"), "plugin.json"} {
		if info, err := os.Stat(filepath.Join(dir, rel)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func readManifestVersion(dir, manifestDir string) string {
	for _, rel := range []string{filepath.Join(manifestDir, "plugin.json"), "plugin.json"} {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			continue
		}
		var m struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &m) == nil && m.Version != "" {
			return m.Version
		}
	}
	return ""
}

// ShareWithProfile shares the approved host plugins for agent into an isolated
// profile directory, and removes any previously shared plugins that are no
// longer approved or no longer present on the host.
func ShareWithProfile(agent, home, profileDir string, allow func(name, fingerprint string) bool) error {
	if home == "" || profileDir == "" || !Supported(agent) {
		return nil
	}
	found, err := Discover(home, agent)
	if err != nil {
		return err
	}
	var approved []Plugin
	for _, p := range found {
		if allow != nil && allow(p.Name, p.Fingerprint) {
			approved = append(approved, p)
		}
	}
	switch agent {
	case "claude":
		return shareClaude(home, profileDir, found, approved)
	case "codex":
		return shareCodex(home, profileDir, found, approved)
	default:
		return nil
	}
}

func shareClaude(home, profileDir string, all, approved []Plugin) error {
	hostRoot := filepath.Join(home, ".claude", "plugins")
	destRoot := filepath.Join(profileDir, "plugins")

	approvedDirect := make(map[string]Plugin)
	var approvedInstalled []Plugin
	for _, p := range approved {
		if p.installed {
			approvedInstalled = append(approvedInstalled, p)
		} else {
			approvedDirect[p.Path] = p
		}
	}

	if err := syncDirectLinks(destRoot, hostRoot, approvedDirect); err != nil {
		return err
	}
	if err := syncClaudeInstalled(destRoot, approvedInstalled); err != nil {
		return err
	}
	return syncClaudeSettings(profileDir, all, approvedInstalled)
}

func syncClaudeInstalled(destRoot string, approved []Plugin) error {
	installedPath := filepath.Join(destRoot, "installed_plugins.json")
	if len(approved) == 0 {
		if err := os.Remove(installedPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	file := claudeInstalledFile{
		Version: 2,
		Plugins: make(map[string]json.RawMessage, len(approved)),
	}
	for _, p := range approved {
		file.Plugins[p.Name] = p.rawEntry
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(installedPath, append(data, '\n'))
}

func syncClaudeSettings(profileDir string, all, approvedInstalled []Plugin) error {
	settingsPath := filepath.Join(profileDir, "settings.json")
	approvedNames := make(map[string]bool, len(approvedInstalled))
	for _, p := range approvedInstalled {
		approvedNames[p.Name] = true
	}
	hostNames := make(map[string]bool, len(all))
	for _, p := range all {
		if p.installed {
			hostNames[p.Name] = true
		}
	}

	var doc map[string]any
	data, err := os.ReadFile(settingsPath)
	if errors.Is(err, fs.ErrNotExist) {
		if len(approvedNames) == 0 {
			return nil
		}
		doc = make(map[string]any)
	} else if err != nil {
		return err
	} else {
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s is not valid", settingsPath)
		}
		if doc == nil {
			doc = make(map[string]any)
		}
	}

	enabled, _ := doc["enabledPlugins"].(map[string]any)
	if enabled == nil {
		if len(approvedNames) == 0 {
			return nil
		}
		enabled = make(map[string]any)
	}
	changed := false
	for name := range approvedNames {
		if v, ok := enabled[name].(bool); !ok || !v {
			enabled[name] = true
			changed = true
		}
	}
	for name := range hostNames {
		if !approvedNames[name] {
			if _, exists := enabled[name]; exists {
				delete(enabled, name)
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	if len(enabled) == 0 {
		delete(doc, "enabledPlugins")
	} else {
		doc["enabledPlugins"] = enabled
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(settingsPath, append(out, '\n'))
}

func shareCodex(home, profileDir string, all, approved []Plugin) error {
	hostRoot := filepath.Join(home, ".codex", "plugins")
	destRoot := filepath.Join(profileDir, "plugins")

	approvedDirect := make(map[string]Plugin)
	approvedCache := make(map[string]Plugin)
	for _, p := range approved {
		if p.cacheRel != "" {
			approvedCache[p.Path] = p
		} else {
			approvedDirect[p.Path] = p
		}
	}

	if err := syncDirectLinks(destRoot, hostRoot, approvedDirect); err != nil {
		return err
	}
	if err := syncCodexCacheLinks(filepath.Join(destRoot, "cache"), filepath.Join(hostRoot, "cache"), approvedCache); err != nil {
		return err
	}
	return syncCodexConfig(profileDir, all, approved)
}

func syncCodexCacheLinks(destCache, hostCache string, approved map[string]Plugin) error {
	// Prune symlinks in destCache pointing into hostCache that are no longer approved.
	_ = filepath.WalkDir(destCache, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := os.Readlink(p)
		if err != nil {
			return nil
		}
		if !strings.HasPrefix(target, hostCache+string(filepath.Separator)) {
			return nil
		}
		if _, ok := approved[target]; !ok {
			_ = os.Remove(p)
		}
		return nil
	})
	for _, p := range approved {
		link := filepath.Join(destCache, p.cacheRel)
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			return err
		}
		if err := os.Symlink(p.Path, link); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return nil
}

func syncCodexConfig(profileDir string, all, approved []Plugin) error {
	cfgPath := filepath.Join(profileDir, "config.toml")
	approvedNames := make(map[string]bool, len(approved))
	for _, p := range approved {
		approvedNames[p.Name] = true
	}
	hostNames := make(map[string]bool, len(all))
	for _, p := range all {
		hostNames[p.Name] = true
	}

	doc := make(map[string]any)
	data, err := os.ReadFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		if len(approvedNames) == 0 {
			return nil
		}
	} else if err != nil {
		return err
	} else if len(bytes.TrimSpace(data)) > 0 {
		if err := toml.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s is not valid", cfgPath)
		}
	}

	pluginsMap, _ := doc["plugins"].(map[string]any)
	if pluginsMap == nil {
		if len(approvedNames) == 0 {
			return nil
		}
		pluginsMap = make(map[string]any)
	}
	changed := false
	for name := range approvedNames {
		entry, _ := pluginsMap[name].(map[string]any)
		if entry == nil {
			entry = make(map[string]any)
		}
		if v, ok := entry["enabled"].(bool); !ok || !v {
			entry["enabled"] = true
			pluginsMap[name] = entry
			changed = true
		}
	}
	for name := range hostNames {
		if !approvedNames[name] {
			if _, exists := pluginsMap[name]; exists {
				delete(pluginsMap, name)
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	if len(pluginsMap) == 0 {
		delete(doc, "plugins")
	} else {
		doc["plugins"] = pluginsMap
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
		return err
	}
	return writeFileAtomic(cfgPath, buf.Bytes())
}

func syncDirectLinks(destRoot, hostRoot string, approved map[string]Plugin) error {
	entries, err := os.ReadDir(destRoot)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		link := filepath.Join(destRoot, e.Name())
		target, err := os.Readlink(link)
		if err != nil || filepath.Dir(target) != hostRoot {
			continue
		}
		if _, ok := approved[target]; !ok {
			if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	for _, p := range approved {
		link := filepath.Join(destRoot, filepath.Base(p.Path))
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		if err := os.MkdirAll(destRoot, 0o700); err != nil {
			return err
		}
		if err := os.Symlink(p.Path, link); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".apx-tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
