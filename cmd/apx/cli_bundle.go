package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/bberka/agentpassage/internal/bundle"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/profilesync"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/setup"
	"github.com/bberka/agentpassage/internal/sharing"
)

const bundleUsage = `Encrypted multi-machine bundles.

Usage:
  apx bundle export -o <path> [flags]   Build an encrypted bundle
  apx bundle inspect <path> [flags]     Show a bundle's manifest summary
  apx bundle import <path> [flags]      Preview and apply a bundle
  apx bundle pull <url> [flags]         Pull an encrypted bundle over HTTPS/loopback

Passphrase (never pass it on the command line):
  --passphrase-env <VAR>                Read the passphrase from environment variable VAR
  --passphrase-file <path>              Read the passphrase from a file
  If neither is set, apx prompts on an interactive terminal.
  --passphrase itself is rejected so passphrases never appear in process lists.

Export flags:
  -o, --out <path>                      Output bundle path (required)
  --sections <a,b,...>                  Sections to include (default: docs,skills,mcp,config,secrets,sessions,usage)
  --include-logins                      Include profile login files
  --full-profile                        Include all profile files (implies --include-logins)
  --data-dir <path>                     apx data directory override
  --home-dir <path>                     User home directory override

Inspect flags:
  --json                                Print a non-secret JSON summary

Import flags:
  --sections <a,b,...>                  Only import these sections
  --conflict skip|overwrite|fail        How to handle existing files (default: skip)
  --dry-run                             Preview without writing any files
  -y, --yes                             Apply without the confirmation prompt
  --backup-dir <path>                   Store overwrite backups under this directory
  --config-dir <path>                   Home/config root override (default: user home)
  --data-dir <path>                     apx data directory override
  --apply-mcp                           Write MCP server definitions into external tool configs
  --sync-profiles                       Run apx profile sync after importing files

Pull flags:
  --url <url>                           Source apx URL (https:// or loopback/SSH-forwarded)
  --key-env <VAR>                       Read the admin API key from environment variable VAR
  --key-file <path>                     Read the admin API key from a file
  --key <admin-key>                     Admin API key (prefer --key-env or --key-file)
  --out <path>                          Save the encrypted bundle to disk
  --import                              Preview, confirm and apply the pulled bundle
  --sections <a,b,...>                  Sections to include or import
  --include-logins                      Include profile login files (opt-in, off by default)
  --full-profile                        Include all profile files (implies --include-logins)
  --conflict skip|overwrite|fail        How to handle existing files (default: skip)
  --dry-run                             Preview without writing any files
  -y, --yes                             Apply without the confirmation prompt
  --backup-dir <path>                   Store overwrite backups under this directory
  --config-dir <path>                   Home/config root override (default: user home)
  --data-dir <path>                     apx data directory override
  --apply-mcp                           Write MCP server definitions into external tool configs
  --sync-profiles                       Run apx profile sync after importing files

Remote access warning: an admin key can call ACP and CLI models, which run agents
on the host with the account's permission mode. Treat it like shell access and
only send it over HTTPS or a loopback/SSH-forwarded address.
`

func defaultBundleSections() []string {
	out := make([]string, 0, len(bundle.ValidSections))
	for _, s := range bundle.ValidSections {
		if s != "logins" {
			out = append(out, s)
		}
	}
	return out
}

type bundleCLIDeps struct {
	stdin          io.Reader
	stdout         io.Writer
	stderr         io.Writer
	readPassphrase func(out io.Writer) (string, error)
	homeDir        func() (string, error)
	dataDir        func() (string, error)
	newSecretStore func(dataDir string) *secrets.Store
	buildVersion   func() string
	syncProfiles   func(profilesync.Options) (*profilesync.Result, error)
}

func defaultBundleCLIDeps() bundleCLIDeps {
	return bundleCLIDeps{
		stdin:          os.Stdin,
		stdout:         os.Stdout,
		stderr:         os.Stderr,
		readPassphrase: readBundlePassphraseInteractive,
		homeDir:        os.UserHomeDir,
		dataDir:        config.DataDir,
		newSecretStore: func(dataDir string) *secrets.Store { return secrets.New(dataDir) },
		buildVersion:   gateway.BuildVersion,
		syncProfiles:   profilesync.SyncAll,
	}
}

func (deps bundleCLIDeps) withDefaults() bundleCLIDeps {
	base := defaultBundleCLIDeps()
	if deps.stdin != nil {
		base.stdin = deps.stdin
	}
	if deps.stdout != nil {
		base.stdout = deps.stdout
	}
	if deps.stderr != nil {
		base.stderr = deps.stderr
	}
	if deps.readPassphrase != nil {
		base.readPassphrase = deps.readPassphrase
	}
	if deps.homeDir != nil {
		base.homeDir = deps.homeDir
	}
	if deps.dataDir != nil {
		base.dataDir = deps.dataDir
	}
	if deps.newSecretStore != nil {
		base.newSecretStore = deps.newSecretStore
	}
	if deps.buildVersion != nil {
		base.buildVersion = deps.buildVersion
	}
	if deps.syncProfiles != nil {
		base.syncProfiles = deps.syncProfiles
	}
	return base
}

func printBundleUsage(w io.Writer) {
	fmt.Fprint(w, bundleUsage)
}

func cmdBundle(args []string) error {
	return runBundleCommand(args, defaultBundleCLIDeps())
}

func runBundleCommand(args []string, deps bundleCLIDeps) error {
	deps = deps.withDefaults()
	if err := rejectPassphraseArg(args); err != nil {
		return err
	}
	if len(args) == 0 {
		printBundleUsage(deps.stdout)
		return nil
	}
	switch args[0] {
	case "export":
		return runBundleExport(args[1:], deps)
	case "inspect":
		return runBundleInspect(args[1:], deps)
	case "import":
		return runBundleImport(args[1:], deps)
	case "pull":
		return runBundlePull(args[1:], deps)
	case "help", "-h", "--help":
		printBundleUsage(deps.stdout)
		return nil
	default:
		return fmt.Errorf("unknown bundle subcommand %q (run `apx bundle --help`)", args[0])
	}
}

// rejectPassphraseArg refuses a passphrase in argv before flag parsing so the
// value is never echoed or handled by the CLI.
func rejectPassphraseArg(args []string) error {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name := strings.TrimLeft(a, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
		}
		if name == "passphrase" {
			return fmt.Errorf("--passphrase is not supported; use --passphrase-env <VAR> or --passphrase-file <PATH> (or the interactive prompt) so the passphrase never appears in command-line arguments")
		}
	}
	return nil
}

// parseInterspersedBundleFlags allows flags before or after positional
// arguments while still delegating validation to flag.FlagSet.
func parseInterspersedBundleFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var flagArgs, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		flagArgs = append(flagArgs, a)
		if strings.Contains(a, "=") {
			continue
		}
		name := strings.TrimLeft(a, "-")
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	parseArgs := flagArgs
	if len(positional) > 0 {
		parseArgs = append(append([]string(nil), flagArgs...), "--")
		parseArgs = append(parseArgs, positional...)
	}
	if err := fs.Parse(parseArgs); err != nil {
		return nil, err
	}
	return fs.Args(), nil
}

func parseBundleSections(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	valid := make(map[string]bool, len(bundle.ValidSections))
	for _, s := range bundle.ValidSections {
		valid[s] = true
	}
	seen := make(map[string]bool)
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		s := strings.ToLower(strings.TrimSpace(part))
		if s == "" {
			return nil, fmt.Errorf("empty section in --sections (valid: %s)", strings.Join(bundle.ValidSections, ", "))
		}
		if !valid[s] {
			return nil, fmt.Errorf("unknown section %q (valid: %s)", s, strings.Join(bundle.ValidSections, ", "))
		}
		if seen[s] {
			return nil, fmt.Errorf("duplicate section %q", s)
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

func resolveBundlePassphrase(deps bundleCLIDeps, envVar, filePath string) (string, error) {
	envVar = strings.TrimSpace(envVar)
	filePath = strings.TrimSpace(filePath)
	if envVar != "" && filePath != "" {
		return "", fmt.Errorf("cannot use both --passphrase-env and --passphrase-file; choose one passphrase source")
	}
	if envVar != "" {
		pass, err := bundle.ReadPassphraseFromEnv(envVar)
		if err != nil {
			if errors.Is(err, bundle.ErrEmptyPassphrase) {
				return "", fmt.Errorf("passphrase environment variable %s is not set or empty", envVar)
			}
			return "", fmt.Errorf("read passphrase from environment variable %s: %w", envVar, err)
		}
		return pass, nil
	}
	if filePath != "" {
		pass, err := bundle.ReadPassphraseFromFile(filePath)
		if err != nil {
			if errors.Is(err, bundle.ErrEmptyPassphrase) {
				return "", fmt.Errorf("passphrase file %s is empty", filePath)
			}
			return "", err
		}
		return pass, nil
	}
	return deps.readPassphrase(deps.stdout)
}

func readBundlePassphraseInteractive(out io.Writer) (string, error) {
	return readBundlePassphraseFromTerminal(os.Stdin.Fd(), out)
}

func readBundlePassphraseFromTerminal(fd uintptr, out io.Writer) (string, error) {
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("a passphrase is required: use --passphrase-env <VAR> or --passphrase-file <PATH> (stdin is not a terminal)")
	}
	fmt.Fprint(out, "Bundle passphrase: ")
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(out)
	if err != nil {
		return "", fmt.Errorf("read passphrase: %w", err)
	}
	pass := strings.TrimRight(string(b), "\r\n")
	if pass == "" {
		return "", bundle.ErrEmptyPassphrase
	}
	return pass, nil
}

func promptBundleConfirm(deps bundleCLIDeps, prompt string) bool {
	fmt.Fprintf(deps.stdout, "%s [y/N]: ", prompt)
	reader := bufio.NewReader(deps.stdin)
	line, err := reader.ReadString('\n')
	if err != nil && len(strings.TrimSpace(line)) == 0 {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

func runBundleExport(args []string, deps bundleCLIDeps) error {
	deps = deps.withDefaults()
	if err := rejectPassphraseArg(args); err != nil {
		return err
	}
	fs := flag.NewFlagSet("bundle export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		outPath, sectionsRaw, passEnv, passFile, dataDirFlag, homeDirFlag string
		includeLogins, fullProfile                                        bool
	)
	fs.StringVar(&outPath, "out", "", "output bundle path")
	fs.StringVar(&outPath, "o", "", "output bundle path")
	fs.StringVar(&sectionsRaw, "sections", "", "comma-separated sections")
	fs.BoolVar(&includeLogins, "include-logins", false, "include profile login files")
	fs.BoolVar(&fullProfile, "full-profile", false, "include all profile files")
	fs.StringVar(&passEnv, "passphrase-env", "", "environment variable holding the passphrase")
	fs.StringVar(&passFile, "passphrase-file", "", "file holding the passphrase")
	fs.StringVar(&dataDirFlag, "data-dir", "", "apx data directory override")
	fs.StringVar(&homeDirFlag, "home-dir", "", "home directory override")

	pos, err := parseInterspersedBundleFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printBundleUsage(deps.stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected argument %q\nusage: apx bundle export -o <path> [--sections ...] [--include-logins] [--full-profile]", pos[0])
	}
	outPath = strings.TrimSpace(outPath)
	if outPath == "" {
		return fmt.Errorf("usage: apx bundle export -o <path> [--sections ...] [--include-logins] [--full-profile]")
	}
	sections, err := parseBundleSections(sectionsRaw)
	if err != nil {
		return err
	}
	if includeLogins || fullProfile {
		if len(sections) == 0 {
			sections = append(defaultBundleSections(), "logins")
		} else if !slices.Contains(sections, "logins") {
			sections = append(sections, "logins")
		}
	}

	dataDir := strings.TrimSpace(dataDirFlag)
	if dataDir == "" {
		dataDir, err = deps.dataDir()
		if err != nil {
			return err
		}
	}
	homeDir := strings.TrimSpace(homeDirFlag)
	if homeDir == "" {
		homeDir, err = deps.homeDir()
		if err != nil {
			return err
		}
	}
	passphrase, err := resolveBundlePassphrase(deps, passEnv, passFile)
	if err != nil {
		return err
	}

	var secretMap map[string]string
	effectiveSections := sections
	if len(effectiveSections) == 0 {
		effectiveSections = defaultBundleSections()
	}
	if slices.Contains(effectiveSections, "secrets") {
		cfg, err := loadBundleConfigIfExists(dataDir)
		if err != nil {
			return err
		}
		if cfg != nil {
			store := deps.newSecretStore(dataDir)
			secretMap = make(map[string]string)
			for _, acct := range cfg.Accounts {
				if acct.ID == "" {
					continue
				}
				if v, err := store.Get(acct.ID); err == nil && v != "" {
					secretMap[acct.ID] = v
				}
			}
		}
	}

	b, err := bundle.Build(bundle.InventoryOptions{
		DataDir:     dataDir,
		HomeDir:     homeDir,
		APXVersion:  deps.buildVersion(),
		Sections:    sections,
		Secrets:     secretMap,
		FullProfile: fullProfile,
	})
	if err != nil {
		return err
	}
	if err := bundle.WriteFile(outPath, b, passphrase); err != nil {
		return err
	}
	writeBundleExportSummary(deps.stdout, outPath, b)
	return nil
}

func loadBundleConfigIfExists(dataDir string) (*config.Config, error) {
	if _, err := os.Stat(config.ConfigPath(dataDir)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat config: %w", err)
	}
	cfg, _, err := config.Load(dataDir)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func writeBundleExportSummary(out io.Writer, outPath string, b *bundle.Bundle) {
	fmt.Fprintf(out, "Exported encrypted bundle to %s\n", outPath)
	fmt.Fprintf(out, "Sections: %s\n", strings.Join(b.Manifest.Sections, ", "))
	fmt.Fprintf(out, "Files: %d (%d bytes)\n", len(b.Manifest.Files), bundleTotalBytes(b.Manifest))
	fmt.Fprintf(out, "Symlinks: %d\n", len(b.Manifest.Symlinks))
	if info, err := os.Stat(outPath); err == nil {
		fmt.Fprintf(out, "Bundle size: %d bytes\n", info.Size())
	}
	if bundleHasSection(b.Manifest.Sections, "logins") {
		fmt.Fprintln(out, "Warning: logins are included; agent credential files are in this bundle. Keep it private.")
	}
}

type bundleInspectSummary struct {
	SchemaVersion            int                  `json:"schema_version"`
	APXVersion               string               `json:"apx_version"`
	CreatedAt                time.Time            `json:"created_at"`
	Source                   bundle.SourceInfo    `json:"source"`
	Sections                 []string             `json:"sections"`
	FileCount                int                  `json:"file_count"`
	TotalBytes               int64                `json:"total_bytes"`
	SymlinkCount             int                  `json:"symlink_count"`
	DereferencedSymlinkCount int                  `json:"dereferenced_symlink_count"`
	MachinePaths             []bundle.MachinePath `json:"machine_paths"`
	AuthItems                []bundle.AuthItem    `json:"auth_items"`
	NeedsRelogin             []bundle.AuthItem    `json:"needs_relogin"`
	MCPFiles                 []string             `json:"mcp_files"`
	ManualNotes              []string             `json:"manual_notes"`
}

func makeBundleInspectSummary(b *bundle.Bundle) bundleInspectSummary {
	m := b.Manifest
	sections := append([]string{}, m.Sections...)
	machinePaths := append([]bundle.MachinePath{}, m.MachinePaths...)
	authItems := append([]bundle.AuthItem{}, m.AuthItems...)
	mcpFiles := bundleMCPFiles(m)
	sectionSet := bundleSectionSet(m.Sections)
	needsRelogin := authItemsNeedingRelogin(authItems, sectionSet)
	manualNotes := make([]string, 0, len(mcpFiles)+1)
	for _, path := range mcpFiles {
		manualNotes = append(manualNotes, path+": MCP entries require manual follow-up; configuration is written separately and not imported automatically")
	}
	if len(mcpFiles) == 0 && sectionSet["mcp"] {
		manualNotes = append(manualNotes, "MCP entries require manual follow-up; configuration is written separately and not imported automatically")
	}
	return bundleInspectSummary{
		SchemaVersion:            m.SchemaVersion,
		APXVersion:               m.APXVersion,
		CreatedAt:                m.CreatedAt,
		Source:                   m.Source,
		Sections:                 sections,
		FileCount:                len(m.Files),
		TotalBytes:               bundleTotalBytes(m),
		SymlinkCount:             len(m.Symlinks),
		DereferencedSymlinkCount: countDereferencedSymlinks(m),
		MachinePaths:             machinePaths,
		AuthItems:                authItems,
		NeedsRelogin:             needsRelogin,
		MCPFiles:                 mcpFiles,
		ManualNotes:              manualNotes,
	}
}

func runBundleInspect(args []string, deps bundleCLIDeps) error {
	deps = deps.withDefaults()
	if err := rejectPassphraseArg(args); err != nil {
		return err
	}
	fs := flag.NewFlagSet("bundle inspect", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var passEnv, passFile string
	var asJSON bool
	fs.StringVar(&passEnv, "passphrase-env", "", "environment variable holding the passphrase")
	fs.StringVar(&passFile, "passphrase-file", "", "file holding the passphrase")
	fs.BoolVar(&asJSON, "json", false, "print a non-secret JSON summary")

	pos, err := parseInterspersedBundleFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printBundleUsage(deps.stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: apx bundle inspect <path> [--json] [--passphrase-env VAR | --passphrase-file PATH]")
	}
	passphrase, err := resolveBundlePassphrase(deps, passEnv, passFile)
	if err != nil {
		return err
	}
	b, err := bundle.ReadFile(pos[0], passphrase)
	if err != nil {
		return err
	}
	summary := makeBundleInspectSummary(b)
	if asJSON {
		enc := json.NewEncoder(deps.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(summary)
	}
	writeBundleInspectSummary(deps.stdout, pos[0], summary)
	return nil
}

func writeBundleInspectSummary(out io.Writer, path string, s bundleInspectSummary) {
	fmt.Fprintf(out, "Bundle: %s\n", path)
	fmt.Fprintf(out, "Schema version: %d\n", s.SchemaVersion)
	fmt.Fprintf(out, "APX version: %s\n", s.APXVersion)
	fmt.Fprintf(out, "Created at: %s\n", s.CreatedAt.Format(time.RFC3339))
	fmt.Fprintf(out, "Source: %s/%s (data dir: %s)\n", s.Source.OS, s.Source.Arch, s.Source.DataDirKind)
	fmt.Fprintf(out, "Sections: %s\n", strings.Join(s.Sections, ", "))
	fmt.Fprintf(out, "Files: %d (%d bytes)\n", s.FileCount, s.TotalBytes)
	fmt.Fprintf(out, "Symlinks dereferenced: %d (of %d)\n", s.DereferencedSymlinkCount, s.SymlinkCount)
	fmt.Fprintf(out, "Machine path warnings: %d\n", len(s.MachinePaths))
	for _, mp := range s.MachinePaths {
		fmt.Fprintf(out, "  - %s%s: %s", mp.Field, bundleAccountSuffix(mp.Account), mp.Value)
		if mp.Note != "" {
			fmt.Fprintf(out, " (%s)", mp.Note)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "Accounts needing re-login: %d\n", len(s.NeedsRelogin))
	for _, item := range s.NeedsRelogin {
		fmt.Fprintf(out, "  - %s (%s, %s)\n", item.Account, item.Backend, item.Kind)
	}
	fmt.Fprintf(out, "Manual follow-up: %d\n", len(s.ManualNotes))
	for _, note := range s.ManualNotes {
		fmt.Fprintf(out, "  - %s\n", note)
	}
}

func runBundleImport(args []string, deps bundleCLIDeps) error {
	deps = deps.withDefaults()
	if err := rejectPassphraseArg(args); err != nil {
		return err
	}
	fs := flag.NewFlagSet("bundle import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		sectionsRaw, passEnv, passFile, conflictRaw string
		configDirFlag, dataDirFlag, backupDirFlag   string
		dryRun, yes, yesShort                       bool
		applyMCP, syncProfiles                      bool
	)
	fs.StringVar(&sectionsRaw, "sections", "", "comma-separated sections")
	fs.StringVar(&passEnv, "passphrase-env", "", "environment variable holding the passphrase")
	fs.StringVar(&passFile, "passphrase-file", "", "file holding the passphrase")
	fs.StringVar(&conflictRaw, "conflict", "skip", "conflict mode: skip, overwrite, or fail")
	fs.BoolVar(&dryRun, "dry-run", false, "preview without writing files")
	fs.BoolVar(&yes, "yes", false, "apply without confirmation")
	fs.BoolVar(&yesShort, "y", false, "alias for --yes")
	fs.StringVar(&backupDirFlag, "backup-dir", "", "directory for overwrite backups")
	fs.StringVar(&configDirFlag, "config-dir", "", "home/config root override")
	fs.StringVar(&dataDirFlag, "data-dir", "", "apx data directory override")
	fs.BoolVar(&applyMCP, "apply-mcp", false, "write MCP server definitions into external tool configs")
	fs.BoolVar(&syncProfiles, "sync-profiles", false, "run profile sync after importing")

	pos, err := parseInterspersedBundleFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printBundleUsage(deps.stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: apx bundle import <path> [--sections ...] [--conflict skip|overwrite|fail] [--dry-run] [--yes]")
	}
	path := pos[0]
	sections, err := parseBundleSections(sectionsRaw)
	if err != nil {
		return err
	}
	conflict, err := parseBundleConflictMode(conflictRaw)
	if err != nil {
		return err
	}
	configDir := strings.TrimSpace(configDirFlag)
	if configDir == "" {
		configDir, err = deps.homeDir()
		if err != nil {
			return err
		}
	}
	dataDir := strings.TrimSpace(dataDirFlag)
	if dataDir == "" {
		dataDir, err = deps.dataDir()
		if err != nil {
			return err
		}
	}
	passphrase, err := resolveBundlePassphrase(deps, passEnv, passFile)
	if err != nil {
		return err
	}
	b, err := bundle.ReadFile(path, passphrase)
	if err != nil {
		return err
	}
	return bundleImportFromBundle(b, path, bundleImportOptions{
		configDir: configDir, dataDir: dataDir, backupDir: backupDirFlag,
		sections: sections, conflict: conflict,
		dryRun: dryRun, yes: yes || yesShort, applyMCP: applyMCP, syncProfiles: syncProfiles,
	}, deps)
}

func resolveBundleAdminKey(deps bundleCLIDeps, keyFlag, keyEnv, keyFile string) (string, error) {
	keyFlag = strings.TrimSpace(keyFlag)
	keyEnv = strings.TrimSpace(keyEnv)
	keyFile = strings.TrimSpace(keyFile)
	sources := 0
	for _, v := range []string{keyFlag, keyEnv, keyFile} {
		if v != "" {
			sources++
		}
	}
	if sources > 1 {
		return "", fmt.Errorf("use only one admin key source: --key, --key-env, or --key-file")
	}
	if keyFlag != "" {
		return keyFlag, nil
	}
	if keyEnv != "" {
		v := strings.TrimSpace(os.Getenv(keyEnv))
		if v == "" {
			return "", fmt.Errorf("admin key environment variable %s is not set or empty", keyEnv)
		}
		return v, nil
	}
	if keyFile != "" {
		data, err := os.ReadFile(keyFile)
		if err != nil {
			return "", fmt.Errorf("read admin key file: %w", err)
		}
		v := strings.TrimSpace(string(data))
		if v == "" {
			return "", fmt.Errorf("admin key file %s is empty", keyFile)
		}
		return v, nil
	}
	return "", nil
}

func runBundlePull(args []string, deps bundleCLIDeps) error {
	deps = deps.withDefaults()
	if err := rejectPassphraseArg(args); err != nil {
		return err
	}
	fs := flag.NewFlagSet("bundle pull", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		urlFlag, keyFlag, keyEnv, keyFile       string
		outPath, sectionsRaw, passEnv, passFile string
		conflictRaw, configDirFlag, dataDirFlag string
		backupDirFlag                           string
		includeLogins, fullProfile              bool
		importBundle, dryRun, yes, yesShort     bool
		applyMCP, syncProfiles                  bool
	)
	fs.StringVar(&urlFlag, "url", "", "source apx URL (https:// or loopback/SSH-forwarded)")
	fs.StringVar(&keyFlag, "key", "", "admin API key (prefer --key-env or --key-file)")
	fs.StringVar(&keyEnv, "key-env", "", "environment variable holding the admin API key")
	fs.StringVar(&keyFile, "key-file", "", "file holding the admin API key")
	fs.StringVar(&outPath, "out", "", "save the encrypted bundle to this path")
	fs.BoolVar(&importBundle, "import", false, "preview, confirm and apply the pulled bundle")
	fs.StringVar(&sectionsRaw, "sections", "", "comma-separated sections")
	fs.BoolVar(&includeLogins, "include-logins", false, "include profile login files (opt-in)")
	fs.BoolVar(&fullProfile, "full-profile", false, "include all profile files (implies --include-logins)")
	fs.StringVar(&passEnv, "passphrase-env", "", "environment variable holding the passphrase")
	fs.StringVar(&passFile, "passphrase-file", "", "file holding the passphrase")
	fs.StringVar(&conflictRaw, "conflict", "skip", "conflict mode: skip, overwrite, or fail")
	fs.BoolVar(&dryRun, "dry-run", false, "preview without writing files")
	fs.BoolVar(&yes, "yes", false, "apply without confirmation")
	fs.BoolVar(&yesShort, "y", false, "alias for --yes")
	fs.StringVar(&backupDirFlag, "backup-dir", "", "directory for overwrite backups")
	fs.StringVar(&configDirFlag, "config-dir", "", "home/config root override")
	fs.StringVar(&dataDirFlag, "data-dir", "", "apx data directory override")
	fs.BoolVar(&applyMCP, "apply-mcp", false, "write MCP server definitions into external tool configs")
	fs.BoolVar(&syncProfiles, "sync-profiles", false, "run profile sync after importing")

	pos, err := parseInterspersedBundleFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printBundleUsage(deps.stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: apx bundle pull <url> [--key-env VAR | --key-file PATH] [--out <path> | --import] [--passphrase-env VAR | --passphrase-file PATH]")
	}
	sourceURL := strings.TrimSpace(urlFlag)
	if len(pos) == 1 {
		if sourceURL != "" {
			return fmt.Errorf("provide the source URL once (either positional or --url)")
		}
		sourceURL = strings.TrimSpace(pos[0])
	}
	if sourceURL == "" {
		return fmt.Errorf("usage: apx bundle pull <url> [--key-env VAR | --key-file PATH] [--out <path> | --import]")
	}
	ofPath := strings.TrimSpace(outPath)
	if !importBundle && ofPath == "" {
		return fmt.Errorf("bundle pull needs --out <path>, --import, or both")
	}
	if err := setup.ValidateSecureURL(sourceURL, "pulling a bundle"); err != nil {
		return err
	}
	adminKey, err := resolveBundleAdminKey(deps, keyFlag, keyEnv, keyFile)
	if err != nil {
		return err
	}
	if adminKey == "" {
		return fmt.Errorf("an admin API key is required to pull a bundle (use --key-env <VAR> or --key-file <PATH>)")
	}
	sections, err := parseBundleSections(sectionsRaw)
	if err != nil {
		return err
	}
	conflict, err := parseBundleConflictMode(conflictRaw)
	if err != nil {
		return err
	}
	if includeLogins || fullProfile {
		if len(sections) == 0 {
			sections = append(defaultBundleSections(), "logins")
		} else if !slices.Contains(sections, "logins") {
			sections = append(sections, "logins")
		}
	}
	passphrase, err := resolveBundlePassphrase(deps, passEnv, passFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	raw, err := setup.FetchEncryptedBundle(ctx, nil, sourceURL, adminKey, setup.BundleExportRequest{
		Passphrase:    passphrase,
		Sections:      sections,
		IncludeLogins: includeLogins || fullProfile,
		FullProfile:   fullProfile,
	})
	if err != nil {
		return err
	}
	if ofPath != "" {
		if err := bundle.WriteEncryptedFile(ofPath, raw); err != nil {
			return err
		}
		fmt.Fprintf(deps.stdout, "Saved encrypted bundle to %s (%d bytes)\n", ofPath, len(raw))
	}
	if !importBundle {
		return nil
	}
	b, err := bundle.Decode(raw, passphrase)
	if err != nil {
		return err
	}
	configDir := strings.TrimSpace(configDirFlag)
	if configDir == "" {
		configDir, err = deps.homeDir()
		if err != nil {
			return err
		}
	}
	dataDir := strings.TrimSpace(dataDirFlag)
	if dataDir == "" {
		dataDir, err = deps.dataDir()
		if err != nil {
			return err
		}
	}
	return bundleImportFromBundle(b, sourceURL, bundleImportOptions{
		configDir: configDir, dataDir: dataDir, backupDir: backupDirFlag,
		sections: sections, conflict: conflict,
		dryRun: dryRun, yes: yes || yesShort, applyMCP: applyMCP, syncProfiles: syncProfiles,
	}, deps)
}

type bundleImportOptions struct {
	configDir, dataDir, backupDir string
	sections                      []string
	conflict                      bundle.ConflictMode
	dryRun, yes                   bool
	applyMCP, syncProfiles        bool
}

func bundleImportFromBundle(b *bundle.Bundle, label string, opts bundleImportOptions, deps bundleCLIDeps) error {
	planOpts := bundle.ImportOptions{
		ConfigDir: opts.configDir,
		DataDir:   opts.dataDir,
		Sections:  opts.sections,
		Conflict:  opts.conflict,
		BackupDir: strings.TrimSpace(opts.backupDir),
	}
	plan, err := bundle.PlanImport(b, planOpts)
	if err != nil {
		return err
	}
	effective := effectiveBundleSections(b.Manifest.Sections, opts.sections)
	runMCP := opts.applyMCP && effective["mcp"]
	var mcpPlan *bundle.MCPPlan
	if runMCP {
		mcpPlan, err = bundle.PlanMCPApply(b, bundle.MCPOptions{
			ConfigDir: opts.configDir,
			Conflict:  opts.conflict,
		})
		if err != nil {
			return err
		}
	}
	writeBundleImportPreview(deps.stdout, label, b, plan, effective, mcpPlan, runMCP, opts.syncProfiles)
	if opts.dryRun {
		fmt.Fprintln(deps.stdout, "Dry run: no files changed.")
		return nil
	}
	if opts.conflict == bundle.ConflictFail && plan.Conflicts() > 0 {
		return fmt.Errorf("%w: %d destination file(s) already exist; no files were changed", bundle.ErrImportConflict, plan.Conflicts())
	}
	if runMCP && opts.conflict == bundle.ConflictFail && mcpPlan.Conflicts() > 0 {
		return fmt.Errorf("%w: %d external MCP config(s) already exist; no files were changed", bundle.ErrImportConflict, mcpPlan.Conflicts())
	}
	if !opts.yes && !promptBundleConfirm(deps, "Proceed with bundle import?") {
		fmt.Fprintln(deps.stdout, "Cancelled.")
		return nil
	}
	applyOpts := planOpts
	if plan.Secrets() > 0 {
		store := deps.newSecretStore(opts.dataDir)
		applyOpts.SecretSetter = store.Set
	}
	res, err := bundle.ApplyImport(b, plan, applyOpts)
	if err != nil {
		return err
	}
	var mcpRes *bundle.MCPApplyResult
	if runMCP && mcpPlan != nil {
		mcpRes, err = bundle.ApplyMCPApply(b, mcpPlan, bundle.MCPOptions{
			ConfigDir: opts.configDir,
			Conflict:  opts.conflict,
		})
		if err != nil {
			return err
		}
	}
	var syncRes *profilesync.Result
	var syncErr error
	if opts.syncProfiles {
		syncRes, syncErr = runBundleProfileSync(deps, opts.dataDir, opts.configDir)
	}
	writeBundleImportResult(deps.stdout, res, mcpRes, opts.syncProfiles, syncRes, syncErr)
	return nil
}

func runBundleProfileSync(deps bundleCLIDeps, dataDir, home string) (*profilesync.Result, error) {
	var off []string
	if choices, err := sharing.Load(dataDir); err == nil {
		off = choices.SkillsOff
	}
	return deps.syncProfiles(profilesync.Options{
		DataDir:   dataDir,
		Home:      home,
		SkillsOff: off,
	})
}

func parseBundleConflictMode(raw string) (bundle.ConflictMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "skip":
		return bundle.ConflictSkip, nil
	case "overwrite":
		return bundle.ConflictOverwrite, nil
	case "fail":
		return bundle.ConflictFail, nil
	default:
		return 0, fmt.Errorf("unknown --conflict %q (expected skip, overwrite, or fail)", raw)
	}
}

func writeBundleImportPreview(out io.Writer, path string, b *bundle.Bundle, plan *bundle.ImportPlan, effective map[string]bool, mcpPlan *bundle.MCPPlan, applyMCP, syncProfiles bool) {
	fmt.Fprintf(out, "Import preview: %s\n", path)
	fmt.Fprintf(out, "Sections: %s\n", strings.Join(bundleSectionsFromSet(effective, b.Manifest.Sections), ", "))
	fmt.Fprintf(out, "Creates: %d\n", plan.Creates())
	fmt.Fprintf(out, "Overwrites: %d\n", plan.Overwrites())
	fmt.Fprintf(out, "Skips: %d\n", plan.Skips())
	fmt.Fprintf(out, "Conflicts: %d\n", plan.Conflicts())

	var secretAccounts []string
	for _, item := range plan.Items {
		if item.Action == bundle.ActionSecret {
			secretAccounts = append(secretAccounts, item.Account)
		}
	}
	sort.Strings(secretAccounts)
	fmt.Fprintf(out, "Secrets to re-seal: %d", len(secretAccounts))
	if len(secretAccounts) > 0 {
		fmt.Fprintf(out, " (%s)", strings.Join(secretAccounts, ", "))
	}
	fmt.Fprintln(out)

	fmt.Fprintf(out, "Machine path warnings: %d\n", len(plan.MachinePaths))
	for _, mp := range plan.MachinePaths {
		fmt.Fprintf(out, "  - %s%s: %s", mp.Field, bundleAccountSuffix(mp.Account), mp.Value)
		if mp.Note != "" {
			fmt.Fprintf(out, " (%s)", mp.Note)
		}
		fmt.Fprintln(out)
	}
	relogin := authItemsNeedingRelogin(plan.AuthItems, effective)
	fmt.Fprintf(out, "Accounts needing re-login: %d\n", len(relogin))
	for _, item := range relogin {
		fmt.Fprintf(out, "  - %s (%s, %s)\n", item.Account, item.Backend, item.Kind)
	}
	fmt.Fprintf(out, "Manual MCP notes: %d\n", len(plan.ManualNotes))
	for _, note := range plan.ManualNotes {
		fmt.Fprintf(out, "  - %s\n", note)
	}
	if plan.Manual() > 0 && !applyMCP {
		fmt.Fprintln(out, "MCP entries require manual follow-up unless --apply-mcp is set.")
	}
	for _, line := range mcpPlan.Lines(applyMCP) {
		fmt.Fprintln(out, line)
	}
	if syncProfiles {
		fmt.Fprintln(out, "Profile sync after import: on")
	} else {
		fmt.Fprintln(out, "Profile sync after import: off")
	}
}

func writeBundleImportResult(out io.Writer, res *bundle.ImportResult, mcpRes *bundle.MCPApplyResult, syncEnabled bool, syncRes *profilesync.Result, syncErr error) {
	fmt.Fprintln(out, "Import complete.")
	fmt.Fprintf(out, "Applied: %d file(s)\n", res.Applied)
	fmt.Fprintf(out, "Skipped: %d file(s)\n", res.Skipped)
	fmt.Fprintf(out, "Secrets re-sealed: %d\n", res.SecretsApplied)
	if len(res.Backups) == 0 {
		fmt.Fprintln(out, "Backups: none")
	} else {
		fmt.Fprintf(out, "Backups: %d\n", len(res.Backups))
		for _, backup := range res.Backups {
			fmt.Fprintf(out, "  - %s\n", backup)
		}
	}
	for _, warning := range res.Warnings {
		fmt.Fprintf(out, "Warning: %s\n", warning)
	}
	if mcpRes != nil {
		for _, line := range bundle.MCPResultLines(mcpRes, true) {
			fmt.Fprintln(out, line)
		}
	}
	if syncEnabled {
		summary := bundle.SummarizeProfileSync(syncRes, syncErr)
		for _, line := range bundle.ProfileSyncLines(summary, true, syncErr) {
			fmt.Fprintln(out, line)
		}
	}
}

func bundleSectionSet(sections []string) map[string]bool {
	out := make(map[string]bool, len(sections))
	for _, s := range sections {
		out[s] = true
	}
	return out
}

func bundleHasSection(sections []string, want string) bool {
	for _, s := range sections {
		if s == want {
			return true
		}
	}
	return false
}

func effectiveBundleSections(manifestSections, requested []string) map[string]bool {
	out := make(map[string]bool)
	if len(requested) == 0 {
		for _, s := range manifestSections {
			out[s] = true
		}
		return out
	}
	wanted := bundleSectionSet(requested)
	for _, s := range manifestSections {
		if wanted[s] {
			out[s] = true
		}
	}
	return out
}

func bundleSectionsFromSet(set map[string]bool, order []string) []string {
	out := make([]string, 0, len(set))
	seen := make(map[string]bool, len(set))
	for _, s := range order {
		if set[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range bundle.ValidSections {
		if set[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func bundleTotalBytes(m bundle.Manifest) int64 {
	var total int64
	for _, f := range m.Files {
		total += f.Size
	}
	return total
}

func countDereferencedSymlinks(m bundle.Manifest) int {
	n := 0
	for _, s := range m.Symlinks {
		if s.DereferencedFrom != "" {
			n++
		}
	}
	return n
}

func bundleMCPFiles(m bundle.Manifest) []string {
	var out []string
	for _, f := range m.Files {
		if f.Section == "mcp" {
			out = append(out, f.Path)
		}
	}
	return out
}

func authItemsNeedingRelogin(items []bundle.AuthItem, sections map[string]bool) []bundle.AuthItem {
	out := make([]bundle.AuthItem, 0)
	for _, item := range items {
		switch item.Kind {
		case "portable_api_key":
			continue
		case "file_login":
			if sections["logins"] {
				continue
			}
			out = append(out, item)
		default:
			out = append(out, item)
		}
	}
	return out
}

func bundleAccountSuffix(account string) string {
	if account == "" {
		return ""
	}
	return " (" + account + ")"
}
