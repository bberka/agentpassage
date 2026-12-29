package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bberka/agentpassage/internal/secrets"
)

// ConflictMode controls what PlanImport and ApplyImport do when a target file
// already exists.
type ConflictMode int

const (
	// ConflictSkip keeps the existing target file (default).
	ConflictSkip ConflictMode = iota
	// ConflictOverwrite replaces the existing target file after backing it up.
	ConflictOverwrite
	// ConflictFail reports the existing target as a conflict and refuses to
	// apply the plan.
	ConflictFail
)

// ImportActionKind describes what ApplyImport will do for a planned item.
type ImportActionKind string

const (
	ActionCreate    ImportActionKind = "create"
	ActionOverwrite ImportActionKind = "overwrite"
	ActionSkip      ImportActionKind = "skip"
	ActionConflict  ImportActionKind = "conflict"
	ActionSecret    ImportActionKind = "secret"
	ActionManual    ImportActionKind = "manual"
)

// Typed errors returned by import operations.
var (
	ErrImportConflict     = errors.New("import conflict")
	ErrUnsafeImportTarget = errors.New("unsafe import target")
)

// ImportOptions controls planning and applying a bundle import.
type ImportOptions struct {
	// ConfigDir is the home/config root that holds .agents, .claude, .codex,
	// .config/opencode and .gemini files. It matches InventoryOptions.HomeDir
	// used when the bundle was built.
	ConfigDir string
	// DataDir is the AgentPassage data directory.
	DataDir string
	// Sections optionally limits the import to the listed sections. Empty
	// imports every section present in the bundle.
	Sections []string
	// Conflict selects how existing target files are handled.
	Conflict ConflictMode
	// SecretSetter re-seals one secret into the target secret store. When nil,
	// secrets.New(DataDir).Set is used.
	SecretSetter func(accountID, secret string) error
	// BackupDir optionally stores overwrite backups under this directory using
	// the target path relative to ConfigDir or DataDir. When empty, existing
	// files are backed up next to the target as <name>.apx.bak.
	BackupDir string
}

// ImportItem describes one planned import action. Secret values are never
// stored in an ImportItem.
type ImportItem struct {
	LogicalPath string
	Section     string
	// Account is set for ActionSecret items only.
	Account     string
	Destination string
	Action      ImportActionKind
	Size        int64
	Note        string
}

// ImportPlan is the read-only result of PlanImport.
type ImportPlan struct {
	Items        []ImportItem
	MachinePaths []MachinePath
	AuthItems    []AuthItem
	ManualNotes  []string
}

// Creates returns the number of files that will be created.
func (p *ImportPlan) Creates() int { return p.count(ActionCreate) }

// Overwrites returns the number of files that will be overwritten.
func (p *ImportPlan) Overwrites() int { return p.count(ActionOverwrite) }

// Skips returns the number of files that will be skipped because they exist.
func (p *ImportPlan) Skips() int { return p.count(ActionSkip) }

// Conflicts returns the number of files that conflict with existing targets.
func (p *ImportPlan) Conflicts() int { return p.count(ActionConflict) }

// Secrets returns the number of secrets that will be re-sealed.
func (p *ImportPlan) Secrets() int { return p.count(ActionSecret) }

// Manual returns the number of items that require manual follow-up.
func (p *ImportPlan) Manual() int { return p.count(ActionManual) }

func (p *ImportPlan) count(kind ImportActionKind) int {
	if p == nil {
		return 0
	}
	n := 0
	for i := range p.Items {
		if p.Items[i].Action == kind {
			n++
		}
	}
	return n
}

// ImportResult reports what ApplyImport changed.
type ImportResult struct {
	Applied        int
	Skipped        int
	SecretsApplied int
	Backups        []string
	Warnings       []string
	ManualNotes    []string
}

type importTarget struct {
	root string
	rel  string // slash-separated path relative to root
	dest string
}

// PlanImport builds a read-only import plan. It never creates or modifies
// files.
func PlanImport(b *Bundle, opts ImportOptions) (*ImportPlan, error) {
	if err := validateBundleForImport(b); err != nil {
		return nil, err
	}
	if err := validateConflictMode(opts.Conflict); err != nil {
		return nil, err
	}
	filter, err := normalizeImportSections(opts.Sections)
	if err != nil {
		return nil, err
	}

	entries := make([]FileEntry, len(b.Manifest.Files))
	copy(entries, b.Manifest.Files)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })

	plan := &ImportPlan{
		MachinePaths: append([]MachinePath(nil), b.Manifest.MachinePaths...),
		AuthItems:    append([]AuthItem(nil), b.Manifest.AuthItems...),
	}

	secretsData, hasSecretsPayload := b.Files["secrets/secrets.json"]
	secretsParsed := false
	var secretMap map[string]string

	for i := range entries {
		entry := &entries[i]
		if !sectionSelected(filter, entry.Section) {
			continue
		}
		if entry.Section == "mcp" {
			if entry.Path == "mcp/tools.json" {
				note := "MCP shared-tool choices are written separately; not imported automatically"
				plan.Items = append(plan.Items, ImportItem{
					LogicalPath: entry.Path,
					Section:     entry.Section,
					Action:      ActionManual,
					Size:        entry.Size,
					Note:        note,
				})
				plan.ManualNotes = append(plan.ManualNotes, entry.Path+": "+note)
			}
			continue
		}
		if entry.Section == "secrets" {
			if entry.Path != "secrets/secrets.json" {
				return nil, fmt.Errorf("%w: unsupported secrets path %q", ErrInvalidBundle, entry.Path)
			}
			if !hasSecretsPayload {
				return nil, fmt.Errorf("%w: missing secrets payload", ErrInvalidBundle)
			}
			if !secretsParsed {
				secretMap, err = parseBundleSecrets(secretsData)
				if err != nil {
					return nil, err
				}
				secretsParsed = true
			}
			accounts := make([]string, 0, len(secretMap))
			for account := range secretMap {
				accounts = append(accounts, account)
			}
			sort.Strings(accounts)
			for _, account := range accounts {
				plan.Items = append(plan.Items, ImportItem{
					LogicalPath: "secrets/secrets.json",
					Section:     "secrets",
					Account:     account,
					Action:      ActionSecret,
					Note:        "re-seal API key into target secret store",
				})
			}
			continue
		}

		target, err := mapLogicalTarget(entry.Path, entry.Section, opts)
		if err != nil {
			return nil, err
		}
		info, exists, err := checkTargetNoSymlink(target.root, target.rel)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", entry.Path, err)
		}
		item := ImportItem{
			LogicalPath: entry.Path,
			Section:     entry.Section,
			Destination: target.dest,
			Size:        entry.Size,
		}
		if exists {
			if info == nil || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: destination for %q is not a regular file", ErrUnsafeImportTarget, entry.Path)
			}
			switch opts.Conflict {
			case ConflictSkip:
				item.Action = ActionSkip
				item.Note = "destination already exists"
			case ConflictOverwrite:
				item.Action = ActionOverwrite
				item.Note = "replace existing file and keep a backup"
			case ConflictFail:
				item.Action = ActionConflict
				item.Note = "destination already exists"
			}
		} else {
			item.Action = ActionCreate
			item.Note = "create file"
		}
		plan.Items = append(plan.Items, item)
	}
	return plan, nil
}

// ApplyImport validates b and plan, then applies the planned file writes,
// backups and secret re-sealing. It never writes raw secret payloads and never
// removes unrelated files.
func ApplyImport(b *Bundle, plan *ImportPlan, opts ImportOptions) (*ImportResult, error) {
	if err := validateBundleForImport(b); err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, fmt.Errorf("%w: nil import plan", ErrInvalidBundle)
	}
	if err := validateConflictMode(opts.Conflict); err != nil {
		return nil, err
	}

	entries := make(map[string]*FileEntry, len(b.Manifest.Files))
	for i := range b.Manifest.Files {
		entries[b.Manifest.Files[i].Path] = &b.Manifest.Files[i]
	}

	type fileOp struct {
		item   *ImportItem
		target importTarget
		data   []byte
		mode   uint32
	}
	type secretOp struct {
		account string
		secret  string
	}

	var (
		ops            []fileOp
		secretOps      []secretOp
		secretMap      map[string]string
		secretsChecked bool
	)
	for i := range plan.Items {
		item := &plan.Items[i]
		if err := validateLogicalPath("import path", item.LogicalPath); err != nil {
			return nil, err
		}
		switch item.Action {
		case ActionManual:
			continue
		case ActionSecret:
			if item.Section != "secrets" {
				return nil, fmt.Errorf("%w: secret item %q is not in the secrets section", ErrInvalidBundle, item.LogicalPath)
			}
			if item.Account == "" {
				return nil, fmt.Errorf("%w: secret item is missing an account id", ErrInvalidBundle)
			}
			if !secretsChecked {
				data, ok := b.Files["secrets/secrets.json"]
				if !ok {
					return nil, fmt.Errorf("%w: missing secrets payload", ErrInvalidBundle)
				}
				var err error
				secretMap, err = parseBundleSecrets(data)
				if err != nil {
					return nil, err
				}
				secretsChecked = true
			}
			value, ok := secretMap[item.Account]
			if !ok {
				return nil, fmt.Errorf("%w: secret for account %q missing from bundle", ErrInvalidBundle, item.Account)
			}
			secretOps = append(secretOps, secretOp{account: item.Account, secret: value})
			continue
		case ActionCreate, ActionOverwrite, ActionSkip, ActionConflict:
			if item.Section == "mcp" || item.Section == "secrets" {
				return nil, fmt.Errorf("%w: unexpected action %q for section %q", ErrInvalidBundle, item.Action, item.Section)
			}
			if item.Action == ActionConflict {
				if opts.Conflict == ConflictFail {
					return nil, fmt.Errorf("%w: %s already exists", ErrImportConflict, item.LogicalPath)
				}
				return nil, fmt.Errorf("%w: plan contains conflict item %q", ErrInvalidBundle, item.LogicalPath)
			}
			target, err := mapLogicalTarget(item.LogicalPath, item.Section, opts)
			if err != nil {
				return nil, err
			}
			if item.Destination != "" && filepath.Clean(item.Destination) != filepath.Clean(target.dest) {
				return nil, fmt.Errorf("%w: destination for %q does not match plan", ErrInvalidBundle, item.LogicalPath)
			}
			info, exists, err := checkTargetNoSymlink(target.root, target.rel)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", item.LogicalPath, err)
			}
			if exists && (info == nil || !info.Mode().IsRegular()) {
				return nil, fmt.Errorf("%w: destination for %q is not a regular file", ErrUnsafeImportTarget, item.LogicalPath)
			}
			if item.Action == ActionSkip {
				continue
			}
			if item.Action == ActionCreate && exists {
				return nil, fmt.Errorf("%w: destination for %q appeared after planning", ErrImportConflict, item.LogicalPath)
			}
			entry, ok := entries[item.LogicalPath]
			if !ok {
				return nil, fmt.Errorf("%w: file %q missing from manifest", ErrInvalidBundle, item.LogicalPath)
			}
			if entry.Section != item.Section {
				return nil, fmt.Errorf("%w: section mismatch for %q", ErrInvalidBundle, item.LogicalPath)
			}
			data, ok := b.Files[item.LogicalPath]
			if !ok {
				return nil, fmt.Errorf("%w: missing content for %q", ErrInvalidBundle, item.LogicalPath)
			}
			ops = append(ops, fileOp{
				item:   item,
				target: target,
				data:   data,
				mode:   effectiveImportMode(item.Section, entry.Mode),
			})
		default:
			return nil, fmt.Errorf("%w: unknown import action %q", ErrInvalidBundle, item.Action)
		}
	}

	res := &ImportResult{
		ManualNotes: append([]string(nil), plan.ManualNotes...),
	}
	for i := range plan.Items {
		if plan.Items[i].Action == ActionSkip {
			res.Skipped++
		}
	}
	if len(secretOps) > 0 && opts.SecretSetter == nil && opts.DataDir == "" {
		return nil, fmt.Errorf("%w: DataDir is required to re-seal secrets", ErrInvalidBundle)
	}

	for i := range ops {
		op := &ops[i]
		if op.item.Action == ActionOverwrite {
			info, exists, err := checkTargetNoSymlink(op.target.root, op.target.rel)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", op.item.LogicalPath, err)
			}
			if exists {
				if info == nil || !info.Mode().IsRegular() {
					return nil, fmt.Errorf("%w: destination for %q is not a regular file", ErrUnsafeImportTarget, op.item.LogicalPath)
				}
				backup, err := backupExistingFile(op.target, opts)
				if err != nil {
					return nil, err
				}
				res.Backups = append(res.Backups, backup)
			}
		}
		if err := writeImportFile(op.target, op.data, op.mode); err != nil {
			return nil, fmt.Errorf("write %q: %w", op.item.LogicalPath, err)
		}
		res.Applied++
	}

	var (
		setter func(accountID, secret string) error = opts.SecretSetter
		store  *secrets.Store
	)
	for _, s := range secretOps {
		if setter == nil {
			if store == nil {
				store = secrets.New(opts.DataDir)
			}
			setter = store.Set
		}
		if err := setter(s.account, s.secret); err != nil {
			return nil, fmt.Errorf("re-seal secret for account %q: %w", s.account, err)
		}
		res.SecretsApplied++
	}
	return res, nil
}

func validateConflictMode(mode ConflictMode) error {
	switch mode {
	case ConflictSkip, ConflictOverwrite, ConflictFail:
		return nil
	default:
		return fmt.Errorf("%w: unknown conflict mode %d", ErrInvalidBundle, mode)
	}
}

func normalizeImportSections(sections []string) (map[string]bool, error) {
	if len(sections) == 0 {
		return nil, nil
	}
	valid := make(map[string]bool, len(ValidSections))
	for _, s := range ValidSections {
		valid[s] = true
	}
	filter := make(map[string]bool, len(sections))
	for _, s := range sections {
		if !valid[s] {
			return nil, fmt.Errorf("%w: invalid section %q", ErrInvalidBundle, s)
		}
		if filter[s] {
			return nil, fmt.Errorf("%w: duplicate section %q", ErrInvalidBundle, s)
		}
		filter[s] = true
	}
	return filter, nil
}

func sectionSelected(filter map[string]bool, section string) bool {
	return filter == nil || filter[section]
}

func validateBundleForImport(b *Bundle) error {
	if b == nil {
		return fmt.Errorf("%w: nil bundle", ErrInvalidBundle)
	}
	if err := b.Manifest.Validate(); err != nil {
		return err
	}
	if len(b.Files) != len(b.Manifest.Files) {
		return fmt.Errorf("%w: file map has %d entries, manifest has %d", ErrInvalidBundle, len(b.Files), len(b.Manifest.Files))
	}
	manifestPaths := make(map[string]bool, len(b.Manifest.Files))
	for i := range b.Manifest.Files {
		entry := &b.Manifest.Files[i]
		manifestPaths[entry.Path] = true
		data, ok := b.Files[entry.Path]
		if !ok {
			return fmt.Errorf("%w: missing content for %q", ErrInvalidBundle, entry.Path)
		}
		if int64(len(data)) != entry.Size {
			return fmt.Errorf("%w: size mismatch for %q", ErrInvalidBundle, entry.Path)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != entry.SHA256 {
			return fmt.Errorf("%w: sha256 mismatch for %q", ErrInvalidBundle, entry.Path)
		}
	}
	for p := range b.Files {
		if !manifestPaths[p] {
			return fmt.Errorf("%w: extra content for %q not in manifest", ErrInvalidBundle, p)
		}
	}
	return nil
}

func parseBundleSecrets(data []byte) (map[string]string, error) {
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil || out == nil {
		return nil, fmt.Errorf("%w: invalid secrets payload", ErrInvalidBundle)
	}
	for account, value := range out {
		if account == "" {
			return nil, fmt.Errorf("%w: secrets payload has an empty account id", ErrInvalidBundle)
		}
		if value == "" {
			return nil, fmt.Errorf("%w: secrets payload has an empty secret for account %q", ErrInvalidBundle, account)
		}
	}
	return out, nil
}

var docLogicalTargets = map[string]string{
	"docs/agents/AGENTS.md":     ".agents/AGENTS.md",
	"docs/claude/CLAUDE.md":     ".claude/CLAUDE.md",
	"docs/codex/AGENTS.md":      ".codex/AGENTS.md",
	"docs/opencode/AGENTS.md":   ".config/opencode/AGENTS.md",
	"docs/claude/settings.json": ".claude/settings.json",
}

var skillLogicalRoots = map[string]string{
	"agents": ".agents/skills",
	"claude": ".claude/skills",
	"codex":  ".codex/skills",
	"gemini": ".gemini/config/skills",
}

func mapLogicalTarget(logical, section string, opts ImportOptions) (importTarget, error) {
	var root, rel string
	switch section {
	case "docs":
		mapped, ok := docLogicalTargets[logical]
		if !ok {
			return importTarget{}, fmt.Errorf("%w: unsupported docs path %q", ErrInvalidBundle, logical)
		}
		root, rel = opts.ConfigDir, mapped
	case "skills":
		rest, ok := strings.CutPrefix(logical, "skills/")
		if !ok || rest == "" {
			return importTarget{}, fmt.Errorf("%w: unsupported skills path %q", ErrInvalidBundle, logical)
		}
		first, tail, hasTail := strings.Cut(rest, "/")
		base, ok := skillLogicalRoots[first]
		if !ok || !hasTail || tail == "" {
			return importTarget{}, fmt.Errorf("%w: unsupported skills path %q", ErrInvalidBundle, logical)
		}
		root, rel = opts.ConfigDir, base+"/"+tail
	case "config":
		if logical != "config/config.toml" {
			return importTarget{}, fmt.Errorf("%w: unsupported config path %q", ErrInvalidBundle, logical)
		}
		root, rel = opts.DataDir, "config.toml"
	case "logins":
		rest, ok := strings.CutPrefix(logical, "logins/")
		if !ok || strings.Count(rest, "/") < 2 {
			return importTarget{}, fmt.Errorf("%w: unsupported logins path %q", ErrInvalidBundle, logical)
		}
		root, rel = opts.DataDir, "profiles/"+rest
	case "sessions":
		rest, ok := strings.CutPrefix(logical, "sessions/")
		if !ok || rest == "" {
			return importTarget{}, fmt.Errorf("%w: unsupported sessions path %q", ErrInvalidBundle, logical)
		}
		root, rel = opts.DataDir, "sessions/"+rest
	case "usage":
		switch logical {
		case "usage/usage.jsonl":
			root, rel = opts.DataDir, "usage.jsonl"
		case "usage/limits.json":
			root, rel = opts.DataDir, "limits.json"
		default:
			return importTarget{}, fmt.Errorf("%w: unsupported usage path %q", ErrInvalidBundle, logical)
		}
	default:
		return importTarget{}, fmt.Errorf("%w: unsupported section %q for file %q", ErrInvalidBundle, section, logical)
	}
	if root == "" {
		if section == "docs" || section == "skills" {
			return importTarget{}, fmt.Errorf("%w: ConfigDir is required for section %q", ErrInvalidBundle, section)
		}
		return importTarget{}, fmt.Errorf("%w: DataDir is required for section %q", ErrInvalidBundle, section)
	}
	root = filepath.Clean(root)
	dest := filepath.Join(root, filepath.FromSlash(rel))
	check, err := filepath.Rel(root, dest)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) || filepath.IsAbs(check) {
		return importTarget{}, fmt.Errorf("%w: path %q escapes destination root", ErrInvalidBundle, logical)
	}
	return importTarget{root: root, rel: rel, dest: dest}, nil
}

// checkTargetNoSymlink verifies that every existing component below root up to
// rel is not a symlink and that ancestors are directories. It only reads the
// filesystem.
func checkTargetNoSymlink(root, rel string) (os.FileInfo, bool, error) {
	parts := strings.Split(rel, "/")
	cur := root
	for i, part := range parts {
		cur = filepath.Join(cur, filepath.FromSlash(part))
		leaf := i == len(parts)-1
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if leaf {
					return nil, false, nil
				}
				continue
			}
			return nil, false, fmt.Errorf("check destination: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("%w: destination path contains symlink %q", ErrUnsafeImportTarget, cur)
		}
		if !leaf {
			if !info.IsDir() {
				return nil, false, fmt.Errorf("%w: destination ancestor %q is not a directory", ErrUnsafeImportTarget, cur)
			}
			continue
		}
		return info, true, nil
	}
	return nil, false, nil
}

func effectiveImportMode(section string, mode uint32) uint32 {
	switch section {
	case "config", "logins", "sessions", "secrets":
		return 0o600
	}
	m := mode & 0o777
	if m == 0 {
		m = 0o600
	}
	return m
}

func ensureTargetDirs(root, relDir string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create target root: %w", err)
	}
	if relDir == "" || relDir == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(relDir, "/") {
		cur = filepath.Join(cur, filepath.FromSlash(part))
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: destination path contains symlink %q", ErrUnsafeImportTarget, cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("%w: destination ancestor %q is not a directory", ErrUnsafeImportTarget, cur)
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check destination directory: %w", err)
		}
		if err := os.Mkdir(cur, 0o700); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("create destination directory: %w", err)
			}
			info, lerr := os.Lstat(cur)
			if lerr != nil {
				return fmt.Errorf("check destination directory: %w", lerr)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: destination path contains symlink %q", ErrUnsafeImportTarget, cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("%w: destination ancestor %q is not a directory", ErrUnsafeImportTarget, cur)
			}
		}
	}
	return nil
}

func writeImportFile(target importTarget, data []byte, mode uint32) error {
	dirRel := path.Dir(target.rel)
	if dirRel == "." {
		dirRel = ""
	}
	if err := ensureTargetDirs(target.root, dirRel); err != nil {
		return err
	}
	info, exists, err := checkTargetNoSymlink(target.root, target.rel)
	if err != nil {
		return err
	}
	if exists && (info == nil || !info.Mode().IsRegular()) {
		return fmt.Errorf("%w: destination is not a regular file", ErrUnsafeImportTarget)
	}
	dir := filepath.Dir(target.dest)
	tmp, err := os.CreateTemp(dir, ".apx-import-*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(os.FileMode(mode)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set file mode: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary file: %w", err)
	}
	if err := os.Rename(tmpName, target.dest); err != nil {
		return fmt.Errorf("replace destination: %w", err)
	}
	cleanup = false
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func backupExistingFile(target importTarget, opts ImportOptions) (string, error) {
	var backupPath string
	if opts.BackupDir != "" {
		backupPath = filepath.Join(opts.BackupDir, filepath.FromSlash(target.rel))
	} else {
		backupPath = target.dest + ".apx.bak"
	}
	if info, err := os.Lstat(backupPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: backup path %q is a symlink", ErrUnsafeImportTarget, backupPath)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: backup path %q is not a regular file", ErrUnsafeImportTarget, backupPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("check backup path: %w", err)
	}
	dir := filepath.Dir(backupPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	src, err := os.Open(target.dest)
	if err != nil {
		return "", fmt.Errorf("open existing file for backup: %w", err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return "", fmt.Errorf("stat existing file for backup: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: existing destination is not a regular file", ErrUnsafeImportTarget)
	}
	tmp, err := os.CreateTemp(dir, ".apx-bak-*")
	if err != nil {
		return "", fmt.Errorf("create temporary backup: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("set backup mode: %w", err)
	}
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temporary backup: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("sync temporary backup: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temporary backup: %w", err)
	}
	if err := os.Rename(tmpName, backupPath); err != nil {
		return "", fmt.Errorf("replace backup: %w", err)
	}
	cleanup = false
	return backupPath, nil
}
