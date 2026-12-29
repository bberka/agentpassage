package bundle

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/profilesync"
)

const mcpDefinitionSchemaVersion = 1

// MCPDefinitionFile is the secret-bearing but scoped MCP payload stored under
// the bundle's mcp section as mcp/<agent>.json.
type MCPDefinitionFile struct {
	SchemaVersion int                  `json:"schema_version"`
	Agent         string               `json:"agent"`
	Servers       []hostmcp.Definition `json:"servers"`
}

// MCPOptions controls planning and applying external MCP config writes.
type MCPOptions struct {
	// ConfigDir is the home/config root that holds the external tool configs.
	ConfigDir string
	// Conflict selects how an existing external tool config is handled.
	Conflict ConflictMode
}

// MCPServerPlan describes one server name's planned action without its
// command secrets, env values, headers or bearer tokens.
type MCPServerPlan struct {
	Name   string
	Action ImportActionKind
}

// MCPTargetPlan describes one external tool config file and the server names
// that would be added, updated, skipped or treated as a conflict.
type MCPTargetPlan struct {
	Agent       string
	LogicalPath string
	RelPath     string
	Destination string
	Backup      string
	Action      ImportActionKind
	Exists      bool
	Servers     []MCPServerPlan
	Note        string
}

// MCPPlan is the read-only result of PlanMCPApply.
type MCPPlan struct {
	Targets []MCPTargetPlan
	Notes   []string
}

// MCPApplyResult reports the MCP configs written by ApplyMCPApply.
type MCPApplyResult struct {
	FilesChanged   int
	ServersAdded   int
	ServersUpdated int
	ServersSkipped int
	Backups        []string
	Warnings       []string
}

// Counts helpers keep preview text short and reusable between CLI and TUI.
func (p *MCPPlan) Added() int   { return p.countServers(ActionCreate) }
func (p *MCPPlan) Updated() int { return p.countServers(ActionOverwrite) }
func (p *MCPPlan) Skipped() int { return p.countServers(ActionSkip) }
func (p *MCPPlan) Conflicts() int {
	if p == nil {
		return 0
	}
	n := 0
	for i := range p.Targets {
		if p.Targets[i].Action == ActionConflict {
			n++
		}
	}
	return n
}

func (p *MCPPlan) countServers(kind ImportActionKind) int {
	if p == nil {
		return 0
	}
	n := 0
	for i := range p.Targets {
		for _, s := range p.Targets[i].Servers {
			if s.Action == kind {
				n++
			}
		}
	}
	return n
}

func (p *MCPPlan) HasBackups() bool {
	if p == nil {
		return false
	}
	for i := range p.Targets {
		if p.Targets[i].Backup != "" {
			return true
		}
	}
	return false
}

// PlanMCPApply builds a strictly read-only plan for writing external MCP
// tool configs from a bundle's mcp definition files. It never creates,
// modifies or backs up files, and it never includes env, header or token
// values in the plan.
func PlanMCPApply(b *Bundle, opts MCPOptions) (*MCPPlan, error) {
	if err := validateBundleForImport(b); err != nil {
		return nil, err
	}
	if err := validateConflictMode(opts.Conflict); err != nil {
		return nil, err
	}
	plan := &MCPPlan{}
	files, err := mcpDefinitionEntries(b)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		for _, entry := range mcpEntries(b) {
			if entry.Path != "mcp/tools.json" {
				plan.Notes = append(plan.Notes, entry.Path+": unsupported MCP bundle entry; skipped")
			}
		}
		return plan, nil
	}
	if opts.ConfigDir == "" {
		return nil, fmt.Errorf("%w: ConfigDir is required to apply MCP configs", ErrInvalidBundle)
	}
	for _, agent := range sortedKeys(files) {
		defs, err := parseMCPDefinitionFile(agent, files[agent])
		if err != nil {
			return nil, err
		}
		target, err := planMCPTarget(agent, defs, opts)
		if err != nil {
			return nil, err
		}
		if target == nil {
			continue
		}
		plan.Targets = append(plan.Targets, *target)
	}
	for _, entry := range mcpEntries(b) {
		if entry.Path == "mcp/tools.json" {
			plan.Notes = append(plan.Notes, "mcp/tools.json: apx shared-tool choices are not written automatically")
		}
	}
	return plan, nil
}

func mcpEntries(b *Bundle) []FileEntry {
	out := make([]FileEntry, 0)
	for _, entry := range b.Manifest.Files {
		if entry.Section == "mcp" {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func mcpDefinitionEntries(b *Bundle) (map[string][]byte, error) {
	out := make(map[string][]byte)
	for _, entry := range mcpEntries(b) {
		if entry.Path == "mcp/tools.json" {
			continue
		}
		rest, ok := strings.CutPrefix(entry.Path, "mcp/")
		if !ok || rest == "" || strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".json") {
			return nil, fmt.Errorf("%w: unsupported MCP bundle path %q", ErrInvalidBundle, entry.Path)
		}
		agent := strings.TrimSuffix(rest, ".json")
		if agent == "host-servers" {
			// Older bundles carried only a secret-free inventory snapshot.
			continue
		}
		data, ok := b.Files[entry.Path]
		if !ok {
			return nil, fmt.Errorf("%w: missing content for %q", ErrInvalidBundle, entry.Path)
		}
		if _, exists := out[agent]; exists {
			return nil, fmt.Errorf("%w: duplicate MCP definition for agent %q", ErrInvalidBundle, agent)
		}
		out[agent] = data
	}
	return out, nil
}

func parseMCPDefinitionFile(pathAgent string, data []byte) ([]hostmcp.Definition, error) {
	var file MCPDefinitionFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%w: invalid MCP definition payload for %q", ErrInvalidBundle, pathAgent)
	}
	if file.SchemaVersion != mcpDefinitionSchemaVersion {
		return nil, fmt.Errorf("%w: unsupported MCP definition schema for %q", ErrInvalidBundle, pathAgent)
	}
	agent := file.Agent
	if agent == "" {
		agent = pathAgent
	}
	if agent != pathAgent {
		return nil, fmt.Errorf("%w: MCP definition agent mismatch for %q", ErrInvalidBundle, pathAgent)
	}
	if !hostmcp.IsWritableAgent(agent) {
		return nil, fmt.Errorf("%w: unsupported MCP target agent %q", ErrInvalidBundle, agent)
	}
	seen := make(map[string]bool, len(file.Servers))
	for i := range file.Servers {
		d := &file.Servers[i]
		if d.Name == "" {
			return nil, fmt.Errorf("%w: MCP definition for %q has an empty server name", ErrInvalidBundle, agent)
		}
		if !validMCPServerName(d.Name) {
			return nil, fmt.Errorf("%w: unsupported MCP server name for %q", ErrInvalidBundle, agent)
		}
		if seen[d.Name] {
			return nil, fmt.Errorf("%w: duplicate MCP server %q for %q", ErrInvalidBundle, d.Name, agent)
		}
		seen[d.Name] = true
		if d.Command == "" && d.URL == "" {
			return nil, fmt.Errorf("%w: MCP server %q for %q has no command or url", ErrInvalidBundle, d.Name, agent)
		}
	}
	return file.Servers, nil
}

func validMCPServerName(name string) bool {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00\r\n") {
		return false
	}
	return true
}

func planMCPTarget(agent string, defs []hostmcp.Definition, opts MCPOptions) (*MCPTargetPlan, error) {
	rel := hostmcp.TargetRelPath(agent)
	if rel == "" {
		return nil, fmt.Errorf("%w: unsupported MCP target agent %q", ErrInvalidBundle, agent)
	}
	target, err := mapMCPTarget(opts.ConfigDir, rel, agent)
	if err != nil {
		return nil, err
	}
	info, exists, err := checkTargetNoSymlink(target.root, target.rel)
	if err != nil {
		return nil, err
	}
	if exists && (info == nil || !info.Mode().IsRegular()) {
		return nil, fmt.Errorf("%w: MCP target for %q is not a regular file", ErrUnsafeImportTarget, agent)
	}
	supported := make([]hostmcp.Definition, 0, len(defs))
	for _, d := range defs {
		if hostmcp.SupportsDefinition(agent, d) {
			supported = append(supported, d)
		}
	}
	plan := &MCPTargetPlan{
		Agent:       agent,
		LogicalPath: "mcp/" + agent + ".json",
		RelPath:     rel,
		Destination: target.dest,
		Exists:      exists,
	}
	if len(supported) == 0 {
		plan.Action = ActionSkip
		plan.Note = "no servers in this entry can be used by " + agent
		for _, d := range defs {
			plan.Servers = append(plan.Servers, MCPServerPlan{Name: d.Name, Action: ActionSkip})
		}
		return plan, nil
	}
	switch {
	case !exists:
		plan.Action = ActionCreate
		plan.Note = "create MCP config file"
		for _, d := range supported {
			plan.Servers = append(plan.Servers, MCPServerPlan{Name: d.Name, Action: ActionCreate})
		}
	case opts.Conflict == ConflictSkip:
		plan.Action = ActionSkip
		plan.Note = "existing MCP config file kept"
		for _, d := range supported {
			plan.Servers = append(plan.Servers, MCPServerPlan{Name: d.Name, Action: ActionSkip})
		}
	case opts.Conflict == ConflictOverwrite:
		raw, err := os.ReadFile(target.dest)
		if err != nil {
			return nil, fmt.Errorf("read existing %s MCP config: %w", agent, err)
		}
		existingNames, err := hostmcp.ExistingServerNames(agent, raw)
		if err != nil {
			return nil, fmt.Errorf("existing %s MCP config %s: %w", agent, target.dest, err)
		}
		plan.Action = ActionOverwrite
		plan.Backup = mcpBackupPath(target.dest)
		plan.Note = "update existing MCP config; preserving unrelated keys; backup to " + plan.Backup
		for _, d := range supported {
			action := ActionCreate
			if existingNames[d.Name] {
				action = ActionOverwrite
			}
			plan.Servers = append(plan.Servers, MCPServerPlan{Name: d.Name, Action: action})
		}
	case opts.Conflict == ConflictFail:
		plan.Action = ActionConflict
		plan.Note = "existing MCP config file conflicts"
		for _, d := range supported {
			plan.Servers = append(plan.Servers, MCPServerPlan{Name: d.Name, Action: ActionSkip})
		}
	default:
		return nil, fmt.Errorf("%w: unknown conflict mode %d", ErrInvalidBundle, opts.Conflict)
	}
	return plan, nil
}

func mapMCPTarget(configDir, rel, agent string) (importTarget, error) {
	if configDir == "" {
		return importTarget{}, fmt.Errorf("%w: ConfigDir is required for MCP target %q", ErrInvalidBundle, agent)
	}
	root := filepath.Clean(configDir)
	dest := filepath.Join(root, filepath.FromSlash(rel))
	check, err := filepath.Rel(root, dest)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) || filepath.IsAbs(check) {
		return importTarget{}, fmt.Errorf("%w: MCP target path %q escapes ConfigDir", ErrInvalidBundle, agent)
	}
	return importTarget{root: root, rel: rel, dest: dest}, nil
}

func mcpBackupPath(dest string) string {
	base := dest + ".apx.bak"
	if _, err := os.Lstat(base); errors.Is(err, os.ErrNotExist) {
		return base
	}
	for i := 1; i < 1000; i++ {
		candidate := fmt.Sprintf("%s.%d", base, i)
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return base
}

// ApplyMCPApply validates b and plan, backs up any existing external config,
// and writes the merged MCP config atomically with mode 0600. It never exposes
// env, header or token values in results or errors.
func ApplyMCPApply(b *Bundle, plan *MCPPlan, opts MCPOptions) (*MCPApplyResult, error) {
	if err := validateBundleForImport(b); err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, fmt.Errorf("%w: nil MCP plan", ErrInvalidBundle)
	}
	if err := validateConflictMode(opts.Conflict); err != nil {
		return nil, err
	}
	files, err := mcpDefinitionEntries(b)
	if err != nil {
		return nil, err
	}
	for i := range plan.Targets {
		tp := &plan.Targets[i]
		switch tp.Action {
		case ActionConflict:
			if opts.Conflict == ConflictFail {
				return nil, fmt.Errorf("%w: %s already exists", ErrImportConflict, tp.Agent)
			}
			return nil, fmt.Errorf("%w: MCP plan contains conflict for %q", ErrInvalidBundle, tp.Agent)
		case ActionCreate, ActionOverwrite, ActionSkip:
		default:
			return nil, fmt.Errorf("%w: unknown MCP plan action %q", ErrInvalidBundle, tp.Action)
		}
	}
	res := &MCPApplyResult{}
	for i := range plan.Targets {
		tp := &plan.Targets[i]
		switch tp.Action {
		case ActionSkip:
			for _, s := range tp.Servers {
				if s.Action == ActionSkip {
					res.ServersSkipped++
				}
			}
			continue
		case ActionCreate, ActionOverwrite:
		default:
			return nil, fmt.Errorf("%w: unknown MCP plan action %q", ErrInvalidBundle, tp.Action)
		}
		if !hostmcp.IsWritableAgent(tp.Agent) {
			return nil, fmt.Errorf("%w: unsupported MCP target agent %q", ErrInvalidBundle, tp.Agent)
		}
		defs, ok := files[tp.Agent]
		if !ok {
			return nil, fmt.Errorf("%w: missing MCP definition for %q", ErrInvalidBundle, tp.Agent)
		}
		parsed, err := parseMCPDefinitionFile(tp.Agent, defs)
		if err != nil {
			return nil, err
		}
		target, err := mapMCPTarget(opts.ConfigDir, tp.RelPath, tp.Agent)
		if err != nil {
			return nil, err
		}
		if filepath.Clean(tp.Destination) != filepath.Clean(target.dest) {
			return nil, fmt.Errorf("%w: MCP destination for %q does not match plan", ErrInvalidBundle, tp.Agent)
		}
		info, exists, err := checkTargetNoSymlink(target.root, target.rel)
		if err != nil {
			return nil, err
		}
		if exists && (info == nil || !info.Mode().IsRegular()) {
			return nil, fmt.Errorf("%w: MCP target for %q is not a regular file", ErrUnsafeImportTarget, tp.Agent)
		}
		switch tp.Action {
		case ActionCreate:
			if exists {
				return nil, fmt.Errorf("%w: MCP config for %q appeared after planning", ErrImportConflict, tp.Agent)
			}
		case ActionOverwrite:
			if !exists {
				return nil, fmt.Errorf("%w: MCP config for %q disappeared after planning", ErrImportConflict, tp.Agent)
			}
		}
		var existing []byte
		if exists {
			existing, err = os.ReadFile(target.dest)
			if err != nil {
				return nil, fmt.Errorf("read existing %s MCP config: %w", tp.Agent, err)
			}
		}
		add, err := hostmcp.WriteConfig(tp.Agent, parsed)
		if err != nil {
			return nil, fmt.Errorf("encode %s MCP config: %w", tp.Agent, err)
		}
		if add == nil {
			for _, s := range tp.Servers {
				if s.Action == ActionSkip {
					res.ServersSkipped++
				}
			}
			continue
		}
		merged, err := hostmcp.MergeCLIConfig(tp.Agent, existing, add)
		if err != nil {
			return nil, fmt.Errorf("merge %s MCP config %s: %w", tp.Agent, target.dest, err)
		}
		if exists {
			backup, err := backupExistingUnique(target)
			if err != nil {
				return nil, err
			}
			res.Backups = append(res.Backups, backup)
		}
		if err := writeImportFile(target, merged, 0o600); err != nil {
			return nil, fmt.Errorf("write %s MCP config: %w", tp.Agent, err)
		}
		res.FilesChanged++
		for _, s := range tp.Servers {
			switch s.Action {
			case ActionCreate:
				res.ServersAdded++
			case ActionOverwrite:
				res.ServersUpdated++
			case ActionSkip:
				res.ServersSkipped++
			}
		}
	}
	return res, nil
}

// backupExistingUnique copies an existing target file to <name>.apx.bak, or a
// numbered .apx.bak.N when that backup name is already present. It uses a
// temp file plus Chmod(0600), Sync, Close and Rename.
func backupExistingUnique(target importTarget) (string, error) {
	backupPath := mcpBackupPath(target.dest)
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
	src, err := os.Open(target.dest)
	if err != nil {
		return "", fmt.Errorf("open existing MCP config for backup: %w", err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return "", fmt.Errorf("stat existing MCP config for backup: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: existing MCP config is not a regular file", ErrUnsafeImportTarget)
	}
	dir := filepath.Dir(backupPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".apx-mcp-bak-*")
	if err != nil {
		return "", fmt.Errorf("create temporary MCP backup: %w", err)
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
		return "", fmt.Errorf("set MCP backup mode: %w", err)
	}
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temporary MCP backup: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("sync temporary MCP backup: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temporary MCP backup: %w", err)
	}
	if err := os.Rename(tmpName, backupPath); err != nil {
		return "", fmt.Errorf("replace MCP backup: %w", err)
	}
	cleanup = false
	return backupPath, nil
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mcpSecretValues returns every value that must never appear in previews or
// logs. It is only used by tests and defensive checks.
func mcpSecretValues(b *Bundle) []string {
	files, _ := mcpDefinitionEntries(b)
	var out []string
	for _, agent := range sortedKeys(files) {
		defs, err := parseMCPDefinitionFile(agent, files[agent])
		if err != nil {
			continue
		}
		for _, d := range defs {
			if d.BearerTokenEnv != "" {
				out = append(out, d.BearerTokenEnv)
			}
			for _, v := range d.Env {
				out = append(out, v)
			}
			for _, v := range d.Headers {
				out = append(out, v)
			}
		}
	}
	return out
}

func containsSecret(text string, b *Bundle) bool {
	for _, v := range mcpSecretValues(b) {
		if v != "" && strings.Contains(text, v) {
			return true
		}
	}
	return false
}

// Lines returns the non-secret preview lines for an MCP apply plan. It never
// includes env, header or token values.
func (p *MCPPlan) Lines(enabled bool) []string {
	if !enabled {
		return []string{"MCP config apply: off (MCP configs are not written)"}
	}
	lines := []string{"MCP config apply: on"}
	if p == nil || len(p.Targets) == 0 {
		lines = append(lines, "MCP targets: none")
	}
	for i := range p.Targets {
		t := &p.Targets[i]
		verb := "skip"
		switch t.Action {
		case ActionCreate:
			verb = "create"
		case ActionOverwrite:
			verb = "update"
		case ActionConflict:
			verb = "conflict"
		}
		lines = append(lines, fmt.Sprintf("  - %s: %s %s", t.Agent, verb, t.Destination))
		if detail := mcpServerPlanDetail(t.Servers); detail != "" {
			lines = append(lines, fmt.Sprintf("      servers: %s", detail))
		}
		if t.Backup != "" {
			lines = append(lines, fmt.Sprintf("      backup: %s (before changes)", filepath.Base(t.Backup)))
		}
	}
	if p != nil {
		for _, note := range p.Notes {
			lines = append(lines, "  - "+note)
		}
	}
	return lines
}

func mcpServerPlanDetail(servers []MCPServerPlan) string {
	if len(servers) == 0 {
		return ""
	}
	var add, update, skip []string
	for _, s := range servers {
		switch s.Action {
		case ActionCreate:
			add = append(add, s.Name)
		case ActionOverwrite:
			update = append(update, s.Name)
		default:
			skip = append(skip, s.Name)
		}
	}
	sort.Strings(add)
	sort.Strings(update)
	sort.Strings(skip)
	var parts []string
	if len(add) > 0 {
		parts = append(parts, "add: "+strings.Join(add, ", "))
	}
	if len(update) > 0 {
		parts = append(parts, "update: "+strings.Join(update, ", "))
	}
	if len(skip) > 0 {
		parts = append(parts, "skip: "+strings.Join(skip, ", "))
	}
	return strings.Join(parts, "; ")
}

// ResultLines returns non-secret summary lines for an MCP apply result.
func MCPResultLines(res *MCPApplyResult, enabled bool) []string {
	if !enabled {
		return nil
	}
	lines := []string{
		fmt.Sprintf("MCP configs updated: %d file(s)", res.FilesChanged),
		fmt.Sprintf("MCP servers: added %d, updated %d, skipped %d", res.ServersAdded, res.ServersUpdated, res.ServersSkipped),
	}
	if len(res.Backups) > 0 {
		lines = append(lines, fmt.Sprintf("MCP backups: %d", len(res.Backups)))
		for _, backup := range res.Backups {
			lines = append(lines, "  - "+backup)
		}
	}
	for _, warning := range res.Warnings {
		lines = append(lines, "Warning: "+warning)
	}
	return lines
}

// ProfileSyncSummary counts the outcomes of a post-import profile sync.
type ProfileSyncSummary struct {
	Linked  int
	Updated int
	Skipped int
	Errors  int
}

// SummarizeProfileSync counts a profilesync result and its error state.
func SummarizeProfileSync(res *profilesync.Result, err error) ProfileSyncSummary {
	out := ProfileSyncSummary{}
	if res != nil {
		for _, a := range res.Actions {
			switch a.Status {
			case profilesync.StatusLinked, profilesync.StatusOK:
				out.Linked++
			case profilesync.StatusBackedUp, profilesync.StatusPruned:
				out.Updated++
			case profilesync.StatusSkipped:
				out.Skipped++
			case profilesync.StatusDrift:
				out.Errors++
			}
		}
	}
	if err != nil && out.Errors == 0 {
		out.Errors = 1
	}
	return out
}

// ProfileSyncLines returns the non-secret summary lines for a profile sync.
func ProfileSyncLines(summary ProfileSyncSummary, enabled bool, err error) []string {
	if !enabled {
		return []string{"Profile sync: off"}
	}
	lines := []string{fmt.Sprintf("Profile sync: linked %d, updated %d, skipped %d, errors %d",
		summary.Linked, summary.Updated, summary.Skipped, summary.Errors)}
	if err != nil {
		lines = append(lines, "  - profile sync error: "+err.Error())
	}
	return lines
}

// SecretFree reports whether text contains no MCP env, header or token values
// from b. Callers use it as a defensive check before printing previews.
func SecretFree(text string, b *Bundle) bool {
	return !containsSecret(text, b)
}
