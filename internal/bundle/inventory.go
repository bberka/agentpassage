package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/hostauth"
	"github.com/bberka/agentpassage/internal/hostmcp"
)

// InventoryOptions controls which portable files Build collects.
type InventoryOptions struct {
	DataDir     string
	HomeDir     string
	APXVersion  string
	Sections    []string
	Secrets     map[string]string
	FullProfile bool
	Now         func() time.Time
	MaxBytes    int64
	MaxEntries  int
}

// hostMCPAgents mirrors the host agents hostmcp.LoadAll understands. Only the
// secret-free Named summaries are written into the bundle.
var hostMCPAgents = []string{
	"claude", "agy", "codex", "grok", "cursor", "gemini", "cline",
	"muse-code", "pi", "opencode", "kilo", "goose", "amp-acp",
}

var defaultInventorySections = []string{
	"docs", "skills", "mcp", "config", "secrets", "sessions", "usage",
}

// profileAuthFiles are the known credential files isolated profiles keep,
// matching internal/hostauth.
var profileAuthFiles = []string{
	".credentials.json",
	".claude.json",
	"auth.json",
	".gemini/oauth_creds.json",
	".gemini/google_accounts.json",
	".gemini/antigravity-cli/oauth_creds.json",
	".gemini/antigravity-cli/antigravity-oauth-token",
	".gemini/antigravity-cli/cache/acp-auth-state.json",
	".config/antigravity/plugin-secrets.json",
	".grok/auth.json",
	".local/share/opencode/auth.json",
}

var docSources = []struct {
	src     string
	logical string
}{
	{".agents/AGENTS.md", "docs/agents/AGENTS.md"},
	{".claude/CLAUDE.md", "docs/claude/CLAUDE.md"},
	{".codex/AGENTS.md", "docs/codex/AGENTS.md"},
	{".config/opencode/AGENTS.md", "docs/opencode/AGENTS.md"},
	{".claude/settings.json", "docs/claude/settings.json"},
}

var skillSources = []struct {
	src     string
	logical string
}{
	{".agents/skills", "skills/agents"},
	{".claude/skills", "skills/claude"},
	{".codex/skills", "skills/codex"},
	{".gemini/config/skills", "skills/gemini"},
}

type inventoryBuilder struct {
	home       string
	dataDir    string
	maxBytes   int64
	maxEntries int

	files     map[string][]byte
	entries   map[string]FileEntry
	symlinks  map[string]SymlinkEntry
	total     int64
	activeDir map[string]bool

	machinePaths []MachinePath
	authItems    []AuthItem
}

// Build collects the selected portable inventory into a validated bundle.
// Missing optional sources are skipped; cycles, unreadable files and limit
// overflows are errors.
func Build(opts InventoryOptions) (*Bundle, error) {
	sections, err := normalizeSections(opts.Sections)
	if err != nil {
		return nil, err
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = MaxPayloadBytes
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = maxTarEntries
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	b := &inventoryBuilder{
		home:       filepath.Clean(opts.HomeDir),
		dataDir:    filepath.Clean(opts.DataDir),
		maxBytes:   maxBytes,
		maxEntries: maxEntries,
		files:      make(map[string][]byte),
		entries:    make(map[string]FileEntry),
		symlinks:   make(map[string]SymlinkEntry),
		activeDir:  make(map[string]bool),
	}
	if opts.HomeDir == "" {
		b.home = ""
	}
	if opts.DataDir == "" {
		b.dataDir = ""
	}

	for _, section := range sections {
		switch section {
		case "docs":
			if err := b.collectDocs(); err != nil {
				return nil, err
			}
		case "skills":
			if err := b.collectSkills(); err != nil {
				return nil, err
			}
		case "mcp":
			if err := b.collectMCP(); err != nil {
				return nil, err
			}
		case "config":
			if err := b.collectConfig(); err != nil {
				return nil, err
			}
		case "secrets":
			if err := b.collectSecrets(opts.Secrets); err != nil {
				return nil, err
			}
		case "logins":
			if err := b.collectLogins(opts.FullProfile); err != nil {
				return nil, err
			}
		case "sessions":
			if err := b.collectSessions(); err != nil {
				return nil, err
			}
		case "usage":
			if err := b.collectUsage(); err != nil {
				return nil, err
			}
		}
	}

	manifest := Manifest{
		SchemaVersion: SchemaVersion,
		CreatedAt:     now(),
		APXVersion:    opts.APXVersion,
		Source: SourceInfo{
			OS:          runtime.GOOS,
			Arch:        runtime.GOARCH,
			DataDirKind: dataDirKind(),
		},
		Sections:     append([]string(nil), sections...),
		Files:        make([]FileEntry, 0, len(b.entries)),
		Symlinks:     make([]SymlinkEntry, 0, len(b.symlinks)),
		MachinePaths: append([]MachinePath(nil), b.machinePaths...),
		AuthItems:    append([]AuthItem(nil), b.authItems...),
	}
	for _, entry := range b.entries {
		manifest.Files = append(manifest.Files, entry)
	}
	sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
	for _, link := range b.symlinks {
		manifest.Symlinks = append(manifest.Symlinks, link)
	}
	sort.Slice(manifest.Symlinks, func(i, j int) bool { return manifest.Symlinks[i].Link < manifest.Symlinks[j].Link })
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	return &Bundle{Manifest: manifest, Files: b.files}, nil
}

func normalizeSections(sections []string) ([]string, error) {
	if len(sections) == 0 {
		return append([]string(nil), defaultInventorySections...), nil
	}
	valid := make(map[string]bool, len(ValidSections))
	for _, s := range ValidSections {
		valid[s] = true
	}
	seen := make(map[string]bool, len(sections))
	out := make([]string, 0, len(sections))
	for _, s := range sections {
		if !valid[s] {
			return nil, fmt.Errorf("%w: invalid section %q", ErrInvalidBundle, s)
		}
		if seen[s] {
			return nil, fmt.Errorf("%w: duplicate section %q", ErrInvalidBundle, s)
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

func dataDirKind() string {
	if strings.TrimSpace(os.Getenv("APX_HOME")) != "" || strings.TrimSpace(os.Getenv("ACPX_HOME")) != "" {
		return "custom"
	}
	switch runtime.GOOS {
	case "darwin":
		return "application_support"
	case "windows":
		return "appdata"
	default:
		return "xdg"
	}
}

func (b *inventoryBuilder) addSymlink(logical string) {
	if _, exists := b.symlinks[logical]; exists {
		return
	}
	b.symlinks[logical] = SymlinkEntry{Link: logical, Target: logical, DereferencedFrom: logical}
}

func (b *inventoryBuilder) addBytes(logical, section string, mode uint32, data []byte) error {
	if int64(len(data)) > b.maxBytes || b.total > b.maxBytes-int64(len(data)) {
		return fmt.Errorf("%w: inventory exceeds %d bytes", ErrPayloadTooLarge, b.maxBytes)
	}
	if len(b.files)+1 > b.maxEntries-1 {
		return fmt.Errorf("%w: inventory exceeds %d entries", ErrPayloadTooLarge, b.maxEntries)
	}
	if _, exists := b.files[logical]; exists {
		return fmt.Errorf("%w: duplicate bundle path %q", ErrInvalidBundle, logical)
	}
	if mode == 0 {
		mode = 0o600
	}
	mode &= 0o777
	sum := sha256.Sum256(data)
	b.files[logical] = data
	b.entries[logical] = FileEntry{
		Path:    logical,
		Size:    int64(len(data)),
		Mode:    mode,
		SHA256:  hex.EncodeToString(sum[:]),
		Section: section,
	}
	b.total += int64(len(data))
	return nil
}

func (b *inventoryBuilder) addFile(src, logical, section string, mode uint32) error {
	info, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat %q: %w", logical, err)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if info.Size() > b.maxBytes || b.total > b.maxBytes-info.Size() {
		return fmt.Errorf("%w: inventory exceeds %d bytes", ErrPayloadTooLarge, b.maxBytes)
	}
	if len(b.files)+1 > b.maxEntries-1 {
		return fmt.Errorf("%w: inventory exceeds %d entries", ErrPayloadTooLarge, b.maxEntries)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read %q: %w", logical, err)
	}
	if mode == 0 {
		mode = uint32(info.Mode().Perm())
	}
	return b.addBytes(logical, section, mode, data)
}

func (b *inventoryBuilder) collectFile(src, logical, section string) error {
	info, err := os.Lstat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat %q: %w", logical, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return symlinkErr(logical, err)
		}
		targetInfo, err := os.Stat(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("stat %q: %w", logical, err)
		}
		if !targetInfo.Mode().IsRegular() {
			return nil
		}
		b.addSymlink(logical)
		return b.addFile(target, logical, section, uint32(targetInfo.Mode().Perm()))
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return b.addFile(src, logical, section, uint32(info.Mode().Perm()))
}

func (b *inventoryBuilder) collectDirRoot(src, logical, section string) error {
	info, err := os.Lstat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat %q: %w", logical, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return symlinkErr(logical, err)
		}
		targetInfo, err := os.Stat(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("stat %q: %w", logical, err)
		}
		if !targetInfo.IsDir() {
			return nil
		}
		b.addSymlink(logical)
		return b.walkResolvedDir(target, logical, section)
	}
	if !info.IsDir() {
		return nil
	}
	return b.walkDir(src, logical, section)
}

func (b *inventoryBuilder) walkDir(srcDir, logical, section string) error {
	real, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("resolve directory %q: %w", logical, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat directory %q: %w", logical, err)
	}
	if !info.IsDir() {
		return nil
	}
	return b.walkResolvedDir(real, logical, section)
}

func (b *inventoryBuilder) walkResolvedDir(realDir, logical, section string) error {
	if b.activeDir[realDir] {
		return fmt.Errorf("symlink cycle at %q", logical)
	}
	b.activeDir[realDir] = true
	defer delete(b.activeDir, realDir)

	entries, err := os.ReadDir(realDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read directory %q: %w", logical, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		childLogical := logical + "/" + name
		childSrc := filepath.Join(realDir, name)
		info, err := os.Lstat(childSrc)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat %q: %w", childLogical, err)
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := filepath.EvalSymlinks(childSrc)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return symlinkErr(childLogical, err)
			}
			targetInfo, err := os.Stat(target)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("stat %q: %w", childLogical, err)
			}
			if targetInfo.IsDir() {
				b.addSymlink(childLogical)
				if err := b.walkResolvedDir(target, childLogical, section); err != nil {
					return err
				}
			} else if targetInfo.Mode().IsRegular() {
				b.addSymlink(childLogical)
				if err := b.addFile(target, childLogical, section, uint32(targetInfo.Mode().Perm())); err != nil {
					return err
				}
			}
		case info.IsDir():
			if err := b.walkDir(childSrc, childLogical, section); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := b.addFile(childSrc, childLogical, section, uint32(info.Mode().Perm())); err != nil {
				return err
			}
		}
	}
	return nil
}

func symlinkErr(logical string, err error) error {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "too many links") || strings.Contains(msg, "too many levels") || strings.Contains(msg, "cycle") {
		return fmt.Errorf("symlink cycle at %q: %w", logical, err)
	}
	return fmt.Errorf("resolve symlink %q: %w", logical, err)
}

func (b *inventoryBuilder) collectDocs() error {
	if b.home == "" {
		return nil
	}
	for _, d := range docSources {
		if err := b.collectFile(filepath.Join(b.home, filepath.FromSlash(d.src)), d.logical, "docs"); err != nil {
			return err
		}
	}
	return nil
}

func (b *inventoryBuilder) collectSkills() error {
	if b.home == "" {
		return nil
	}
	for _, s := range skillSources {
		if err := b.collectDirRoot(filepath.Join(b.home, filepath.FromSlash(s.src)), s.logical, "skills"); err != nil {
			return err
		}
	}
	return nil
}

func (b *inventoryBuilder) collectMCP() error {
	if b.dataDir != "" {
		if err := b.collectFile(filepath.Join(b.dataDir, "tools.json"), "mcp/tools.json", "mcp"); err != nil {
			return err
		}
	}
	if b.home == "" {
		return nil
	}
	type namedServer struct {
		Agent       string `json:"agent"`
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
		Summary     string `json:"summary,omitempty"`
	}
	var servers []namedServer
	for _, agent := range hostMCPAgents {
		named, err := hostmcp.LoadAll(b.home, agent, "")
		if err != nil {
			continue
		}
		for _, n := range named {
			servers = append(servers, namedServer{
				Agent:       agent,
				Name:        n.Name,
				Fingerprint: n.Fingerprint,
				Summary:     n.Summary,
			})
		}
	}
	if len(servers) == 0 {
		return nil
	}
	sort.Slice(servers, func(i, j int) bool {
		if servers[i].Agent != servers[j].Agent {
			return servers[i].Agent < servers[j].Agent
		}
		if servers[i].Name != servers[j].Name {
			return servers[i].Name < servers[j].Name
		}
		return servers[i].Fingerprint < servers[j].Fingerprint
	})
	data, err := json.MarshalIndent(servers, "", "  ")
	if err != nil {
		return fmt.Errorf("encode host MCP snapshot: %w", err)
	}
	data = append(data, '\n')
	return b.addBytes("mcp/host-servers.json", "mcp", 0o600, data)
}

func (b *inventoryBuilder) collectConfig() error {
	if b.dataDir == "" {
		return nil
	}
	path := filepath.Join(b.dataDir, "config.toml")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat config: %w", err)
	}
	if err := b.collectFile(path, "config/config.toml", "config"); err != nil {
		return err
	}
	cfg := config.Default()
	if _, err := toml.DecodeFile(path, cfg); err != nil {
		return fmt.Errorf("parse config.toml: %w", err)
	}
	cfg.Normalize()
	for _, account := range cfg.Accounts {
		id := account.ID
		if id == "" {
			id = account.Name
		}
		if account.DefaultCwd != "" {
			b.machinePaths = append(b.machinePaths, MachinePath{
				Field:   "default_cwd",
				Account: id,
				Value:   account.DefaultCwd,
				Note:    "rewrite on import",
			})
		}
		for _, folder := range account.SandboxFolders {
			b.machinePaths = append(b.machinePaths, MachinePath{
				Field:   "sandbox_folders",
				Account: id,
				Value:   folder,
				Note:    "rewrite on import",
			})
		}
		for _, folder := range account.SandboxReadFolders {
			b.machinePaths = append(b.machinePaths, MachinePath{
				Field:   "sandbox_read_folders",
				Account: id,
				Value:   folder,
				Note:    "rewrite on import",
			})
		}

		kind := ""
		switch account.Kind {
		case config.KindAPIKey:
			kind = "portable_api_key"
		case config.KindWebChat:
			kind = "browser_extension_re_pair"
		default:
			if pdir, err := config.ProfileDir(b.dataDir, account.Backend, account.Name); err == nil &&
				hostauth.ProfileHasAuth(account.Backend, pdir) {
				kind = "file_login"
			} else if b.home != "" {
				if detected, ok := hostauth.Detect(account.Backend, b.home); ok {
					if detected.KeyringOnly {
						kind = "keyring_only_re_login"
					} else if detected.CanCopyFiles {
						kind = "file_login"
					}
				}
			}
		}
		if kind != "" {
			b.authItems = append(b.authItems, AuthItem{
				Account: id,
				Backend: account.Backend,
				Kind:    kind,
			})
		}
	}
	if cfg.ACP.APIKeyHarnessDir != "" {
		b.machinePaths = append(b.machinePaths, MachinePath{
			Field: "acp.api_key_harness_dir",
			Value: cfg.ACP.APIKeyHarnessDir,
			Note:  "rewrite on import",
		})
	}
	return nil
}

func (b *inventoryBuilder) collectSecrets(secrets map[string]string) error {
	if len(secrets) == 0 {
		return nil
	}
	data, err := json.MarshalIndent(secrets, "", "  ")
	if err != nil {
		return fmt.Errorf("encode secrets: %w", err)
	}
	data = append(data, '\n')
	return b.addBytes("secrets/secrets.json", "secrets", 0o600, data)
}

func (b *inventoryBuilder) collectLogins(fullProfile bool) error {
	if b.dataDir == "" {
		return nil
	}
	profilesRoot := filepath.Join(b.dataDir, "profiles")
	if _, err := os.Lstat(profilesRoot); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat profiles: %w", err)
	}
	if fullProfile {
		return b.collectDirRoot(profilesRoot, "logins", "logins")
	}
	backends, err := os.ReadDir(profilesRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read profiles: %w", err)
	}
	for _, backendEntry := range backends {
		backendPath := filepath.Join(profilesRoot, backendEntry.Name())
		if !pathIsDir(backendPath, backendEntry) {
			continue
		}
		accounts, err := os.ReadDir(backendPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("read profiles: %w", err)
		}
		for _, accountEntry := range accounts {
			profilePath := filepath.Join(backendPath, accountEntry.Name())
			if !pathIsDir(profilePath, accountEntry) {
				continue
			}
			for _, rel := range profileAuthFiles {
				src := filepath.Join(profilePath, filepath.FromSlash(rel))
				logical := "logins/" + backendEntry.Name() + "/" + accountEntry.Name() + "/" + rel
				if err := b.collectFile(src, logical, "logins"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func pathIsDir(path string, entry os.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (b *inventoryBuilder) collectSessions() error {
	if b.dataDir == "" {
		return nil
	}
	return b.collectDirRoot(filepath.Join(b.dataDir, "sessions"), "sessions", "sessions")
}

func (b *inventoryBuilder) collectUsage() error {
	if b.dataDir == "" {
		return nil
	}
	if err := b.collectFile(filepath.Join(b.dataDir, "usage.jsonl"), "usage/usage.jsonl", "usage"); err != nil {
		return err
	}
	return b.collectFile(filepath.Join(b.dataDir, "limits.json"), "usage/limits.json", "usage")
}
