package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

type gcCandidate struct {
	Category string
	Path     string
	Bytes    int64
}

type gcCategorySummary struct {
	Category string `json:"category"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	Removed  int    `json:"removed,omitempty"`
	Failed   int    `json:"failed,omitempty"`
}

type gcReport struct {
	Apply              bool                `json:"apply"`
	Categories         []gcCategorySummary `json:"categories"`
	TotalFiles         int                 `json:"total_files"`
	TotalBytes         int64               `json:"total_bytes"`
	Removed            int                 `json:"removed"`
	Reclaimed          int64               `json:"reclaimed_bytes"`
	Failed             int                 `json:"failed"`
	CompressedSessions int                 `json:"compressed_sessions,omitempty"`
	CompressedSaved    int64               `json:"compressed_saved_bytes,omitempty"`
	CompressHint       *gcCategorySummary  `json:"compress_hint,omitempty"`
	SessionsHint       *gcCategorySummary  `json:"sessions_hint,omitempty"`
	AgyHint            *gcCategorySummary  `json:"agy_hint,omitempty"`
}

type gcOptions struct {
	Apply            bool
	SessionsDays     int
	CompressSessions bool
	KeepBackups      int
	IncludeAgy       bool
	AgyDays          int
	JSON             bool
}

func cmdGC(args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	var opt gcOptions
	fs.BoolVar(&opt.Apply, "apply", false, "delete matched files (default is dry-run)")
	fs.IntVar(&opt.SessionsDays, "sessions-days", 0, "prune apx session files older than N days (0 keeps all; breaks resume for pruned threads)")
	fs.BoolVar(&opt.CompressSessions, "compress-sessions", false, "gzip-compress uncompressed sessions/*.json files to compact .json.gz")
	fs.IntVar(&opt.KeepBackups, "keep-backups", 5, "keep the newest N dated config.toml backup files per prefix")
	fs.BoolVar(&opt.IncludeAgy, "include-agy", false, "also prune old conversation units under profiles/agy/*/.gemini/antigravity-cli/{conversations,brain}")
	fs.IntVar(&opt.AgyDays, "agy-days", 30, "age threshold in days for agy conversation/brain units")
	fs.BoolVar(&opt.JSON, "json", false, "print report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if opt.SessionsDays < 0 || opt.KeepBackups < 0 || opt.AgyDays < 0 {
		return fmt.Errorf("days and keep counts must be >= 0")
	}

	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	rep := runGC(dataDir, opt, time.Now())

	if opt.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	mode := "Dry run (nothing deleted; pass --apply to clean)"
	if rep.Apply {
		mode = "Cleanup complete"
	}
	fmt.Println(mode)
	if len(rep.Categories) == 0 {
		fmt.Println("  Nothing to clean.")
	}
	for _, c := range rep.Categories {
		extra := ""
		if rep.Apply {
			extra = fmt.Sprintf(" (removed %d, failed %d)", c.Removed, c.Failed)
		}
		fmt.Printf("  %-22s %6d file(s)  %10s%s\n", c.Category, c.Files, fmtBytes(c.Bytes), extra)
	}
	if rep.Apply {
		fmt.Printf("Total: %d/%d file(s) removed, %s reclaimed (%d skipped/locked)\n",
			rep.Removed, rep.TotalFiles, fmtBytes(rep.Reclaimed), rep.Failed)
		if rep.CompressedSessions > 0 {
			fmt.Printf("Compressed: %d session(s), saved %s\n", rep.CompressedSessions, fmtBytes(rep.CompressedSaved))
		}
	} else {
		fmt.Printf("Total reclaimable: %d file(s), %s\n", rep.TotalFiles, fmtBytes(rep.TotalBytes))
	}
	if rep.CompressHint != nil && rep.CompressHint.Files > 0 {
		fmt.Printf("\nHint: sessions/ has %d uncompressed .json file(s) (%s).\n",
			rep.CompressHint.Files, fmtBytes(rep.CompressHint.Bytes))
		fmt.Println("      Pass --compress-sessions (and --apply) to gzip-compress them (~80% smaller, keeps resume).")
	}
	if rep.SessionsHint != nil && rep.SessionsHint.Files > 0 {
		fmt.Printf("\nHint: sessions/ has %d file(s) (%s) older than 30d.\n",
			rep.SessionsHint.Files, fmtBytes(rep.SessionsHint.Bytes))
		fmt.Println("      Pass --sessions-days 30 (and --apply) to prune them (breaks resume for those threads).")
	}
	if rep.AgyHint != nil && rep.AgyHint.Files > 0 {
		fmt.Printf("\nHint: profiles/agy has %d old file(s) (%s) in conversation/brain units older than %dd.\n",
			rep.AgyHint.Files, fmtBytes(rep.AgyHint.Bytes), opt.AgyDays)
		fmt.Printf("      Re-run with --include-agy --agy-days %d (and --apply) to prune them.\n", opt.AgyDays)
	}
	return nil
}

func runGC(dataDir string, opt gcOptions, now time.Time) gcReport {
	var cands []gcCandidate
	cands = append(cands, collectStaleBinFiles(dataDir)...)
	cands = append(cands, collectOldBackups(dataDir, opt.KeepBackups)...)
	cands = append(cands, collectOldSessions(dataDir, opt.SessionsDays, now)...)

	var sessionsHint *gcCategorySummary
	if opt.SessionsDays == 0 {
		old := collectOldSessions(dataDir, 30, now)
		var n int
		var sz int64
		for _, c := range old {
			if c.Category == "sessions" {
				n++
				sz += c.Bytes
			}
		}
		if n > 0 {
			sessionsHint = &gcCategorySummary{Category: "sessions", Files: n, Bytes: sz}
		}
	}

	agyCands := collectOldAgyFiles(dataDir, opt.AgyDays, now)
	var agyHint *gcCategorySummary
	if opt.IncludeAgy {
		cands = append(cands, agyCands...)
	} else if len(agyCands) > 0 {
		var total int64
		for _, c := range agyCands {
			total += c.Bytes
		}
		agyHint = &gcCategorySummary{
			Category: "agy-profiles",
			Files:    len(agyCands),
			Bytes:    total,
		}
	}

	rep := gcReport{Apply: opt.Apply, SessionsHint: sessionsHint, AgyHint: agyHint}
	byCat := make(map[string]*gcCategorySummary)
	var order []string
	for _, c := range cands {
		cs, ok := byCat[c.Category]
		if !ok {
			cs = &gcCategorySummary{Category: c.Category}
			byCat[c.Category] = cs
			order = append(order, c.Category)
		}
		cs.Files++
		cs.Bytes += c.Bytes
		rep.TotalFiles++
		rep.TotalBytes += c.Bytes
		if opt.Apply {
			if err := os.Remove(c.Path); err != nil {
				cs.Failed++
				rep.Failed++
			} else {
				cs.Removed++
				rep.Removed++
				rep.Reclaimed += c.Bytes
			}
		}
	}
	for _, name := range order {
		rep.Categories = append(rep.Categories, *byCat[name])
	}

	toCompress := collectUncompressedSessions(dataDir, cands)
	if opt.CompressSessions && len(toCompress) > 0 {
		cs := gcCategorySummary{Category: "sessions-compress", Files: len(toCompress)}
		for _, c := range toCompress {
			cs.Bytes += c.Bytes
			if opt.Apply {
				saved, err := compressSessionFile(c.Path)
				if err != nil {
					cs.Failed++
					rep.Failed++
				} else {
					cs.Removed++
					rep.CompressedSessions++
					rep.CompressedSaved += saved
					rep.Reclaimed += saved
				}
			}
		}
		rep.Categories = append(rep.Categories, cs)
	} else if !opt.CompressSessions && len(toCompress) > 0 {
		var total int64
		for _, c := range toCompress {
			total += c.Bytes
		}
		rep.CompressHint = &gcCategorySummary{Category: "sessions-compress", Files: len(toCompress), Bytes: total}
	}
	return rep
}

func collectUncompressedSessions(dataDir string, deleting []gcCandidate) []gcCandidate {
	sessDir := filepath.Join(dataDir, "sessions")
	if isSymlink(sessDir) {
		return nil
	}
	drop := make(map[string]bool, len(deleting))
	for _, c := range deleting {
		drop[c.Path] = true
	}
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return nil
	}
	var out []gcCandidate
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if name == "index.json" || !strings.HasSuffix(name, ".json") {
			continue
		}
		full := filepath.Join(sessDir, name)
		if drop[full] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, gcCandidate{Category: "sessions-compress", Path: full, Bytes: info.Size()})
	}
	return out
}

func compressSessionFile(jsonPath string) (int64, error) {
	info, err := os.Stat(jsonPath)
	if err != nil {
		return 0, err
	}
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return 0, err
	}
	// Re-marshal compactly to drop indentation before gzipping.
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return 0, fmt.Errorf("invalid session JSON: %s", jsonPath)
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	if _, err := gw.Write(compact.Bytes()); err != nil {
		_ = gw.Close()
		return 0, err
	}
	if err := gw.Close(); err != nil {
		return 0, err
	}
	dir := filepath.Dir(jsonPath)
	gzPath := jsonPath + ".gz"
	tmp, err := os.CreateTemp(dir, filepath.Base(jsonPath)+".*.tmp")
	if err != nil {
		return 0, err
	}
	_, err = tmp.Write(gz.Bytes())
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_ = os.Chtimes(tmp.Name(), info.ModTime(), info.ModTime())
		err = os.Rename(tmp.Name(), gzPath)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return 0, err
	}
	if err := os.Remove(jsonPath); err != nil {
		return 0, err
	}
	saved := info.Size() - int64(gz.Len())
	if saved < 0 {
		saved = 0
	}
	return saved, nil
}

func isStaleBinName(name string) bool {
	if strings.HasPrefix(name, ".update_test") || strings.HasSuffix(name, ".old") || strings.HasSuffix(name, ".old.exe") {
		return true
	}
	if idx := strings.LastIndex(name, ".old."); idx > 0 {
		suffix := name[idx+len(".old."):]
		if _, err := strconv.Atoi(suffix); err == nil {
			return true
		}
	}
	return false
}

func collectStaleBinFiles(dataDir string) []gcCandidate {
	binDir := filepath.Join(dataDir, "bin")
	if isSymlink(binDir) {
		return nil
	}
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return nil
	}
	var out []gcCandidate
	for _, e := range entries {
		if !e.Type().IsRegular() || !isStaleBinName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, gcCandidate{
			Category: "bin-leftovers",
			Path:     filepath.Join(binDir, e.Name()),
			Bytes:    info.Size(),
		})
	}
	return out
}

func collectOldBackups(dataDir string, keep int) []gcCandidate {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return nil
	}
	type backupItem struct {
		path    string
		size    int64
		modTime time.Time
	}
	collectPrefix := func(prefix string) []gcCandidate {
		var items []backupItem
		for _, e := range entries {
			if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			items = append(items, backupItem{
				path:    filepath.Join(dataDir, e.Name()),
				size:    info.Size(),
				modTime: info.ModTime(),
			})
		}
		if len(items) <= keep {
			return nil
		}
		sort.Slice(items, func(i, j int) bool {
			if !items[i].modTime.Equal(items[j].modTime) {
				return items[i].modTime.After(items[j].modTime)
			}
			return items[i].path > items[j].path
		})
		var out []gcCandidate
		for _, it := range items[keep:] {
			out = append(out, gcCandidate{
				Category: "config-backups",
				Path:     it.path,
				Bytes:    it.size,
			})
		}
		return out
	}
	var out []gcCandidate
	out = append(out, collectPrefix("config.toml.bak-")...)
	out = append(out, collectPrefix("config.toml.corrupt-")...)
	return out
}

func sessionUpdatedAt(path string, fallback time.Time) time.Time {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	if strings.HasSuffix(path, ".json.gz") {
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return fallback
		}
		defer gr.Close()
		raw, err = io.ReadAll(gr)
		if err != nil {
			return fallback
		}
	}
	var hdr struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if json.Unmarshal(raw, &hdr) != nil || hdr.UpdatedAt.IsZero() {
		return fallback
	}
	return hdr.UpdatedAt
}

func collectOldSessions(dataDir string, days int, now time.Time) []gcCandidate {
	sessDir := filepath.Join(dataDir, "sessions")
	if isSymlink(sessDir) {
		return nil
	}
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return nil
	}
	cutoff := now.AddDate(0, 0, -days)
	tmpCutoff := now.Add(-time.Hour)
	var out []gcCandidate
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		info, err := e.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(sessDir, name)
		switch {
		case strings.HasSuffix(name, ".tmp") && info.ModTime().Before(tmpCutoff):
			out = append(out, gcCandidate{
				Category: "session-temps",
				Path:     fullPath,
				Bytes:    info.Size(),
			})
		case days > 0 && name != "index.json" && (strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.gz")) && info.ModTime().Before(cutoff):
			if sessionUpdatedAt(fullPath, info.ModTime()).Before(cutoff) {
				out = append(out, gcCandidate{
					Category: "sessions",
					Path:     fullPath,
					Bytes:    info.Size(),
				})
			}
		}
	}
	return out
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink != 0
}

func safeRealSubdir(root, path string) (string, bool) {
	if isSymlink(path) {
		return "", false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return "", false
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(realRoot, realPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return realPath, true
}

func convStem(name string) string {
	for _, suffix := range []string{"-wal", "-shm", "-journal", ".tmp"} {
		name = strings.TrimSuffix(name, suffix)
	}
	if idx := strings.IndexByte(name, '.'); idx > 0 {
		return name[:idx]
	}
	return name
}

func collectOldAgyFiles(dataDir string, days int, now time.Time) []gcCandidate {
	if days <= 0 {
		return nil
	}
	agyRoot := filepath.Join(dataDir, "profiles", "agy")
	if isSymlink(filepath.Join(dataDir, "profiles")) || isSymlink(agyRoot) {
		return nil
	}
	accounts, err := os.ReadDir(agyRoot)
	if err != nil {
		return nil
	}
	cutoff := now.AddDate(0, 0, -days)
	tmpCutoff := now.Add(-time.Hour)
	var out []gcCandidate
	for _, acct := range accounts {
		if !acct.IsDir() || acct.Type()&os.ModeSymlink != 0 {
			continue
		}
		geminiDir := filepath.Join(agyRoot, acct.Name(), ".gemini")
		if _, ok := safeRealSubdir(agyRoot, geminiDir); !ok {
			continue
		}
		cliDir := filepath.Join(geminiDir, "antigravity-cli")
		if _, ok := safeRealSubdir(agyRoot, cliDir); !ok {
			continue
		}
		// Leftover .tmp files at CLI root.
		if rootEntries, err := os.ReadDir(cliDir); err == nil {
			for _, e := range rootEntries {
				if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".tmp") {
					continue
				}
				info, err := e.Info()
				if err != nil || !info.ModTime().Before(tmpCutoff) {
					continue
				}
				out = append(out, gcCandidate{
					Category: "agy-profiles",
					Path:     filepath.Join(cliDir, e.Name()),
					Bytes:    info.Size(),
				})
			}
		}

		// Group conversations/ files by stem (keeps SQLite db + -wal/-shm/-journal together).
		convDir := filepath.Join(cliDir, "conversations")
		if _, ok := safeRealSubdir(agyRoot, convDir); ok {
			out = append(out, collectGroupedUnits(convDir, cutoff)...)
		}
		// Group brain/ entries per conversation subdirectory (or loose file stem).
		brainDir := filepath.Join(cliDir, "brain")
		if _, ok := safeRealSubdir(agyRoot, brainDir); ok {
			out = append(out, collectGroupedUnits(brainDir, cutoff)...)
		}
	}
	return out
}

func collectGroupedUnits(baseDir string, cutoff time.Time) []gcCandidate {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil
	}
	type unit struct {
		newest time.Time
		files  []gcCandidate
	}
	units := make(map[string]*unit)
	addFile := func(key, path string, size int64, modTime time.Time) {
		u, ok := units[key]
		if !ok {
			u = &unit{}
			units[key] = u
		}
		if modTime.After(u.newest) {
			u.newest = modTime
		}
		u.files = append(u.files, gcCandidate{
			Category: "agy-profiles",
			Path:     path,
			Bytes:    size,
		})
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		full := filepath.Join(baseDir, e.Name())
		if e.Type().IsRegular() {
			info, err := e.Info()
			if err != nil {
				continue
			}
			addFile("f:"+convStem(e.Name()), full, info.Size(), info.ModTime())
			continue
		}
		if !e.IsDir() {
			continue
		}
		key := "d:" + e.Name()
		_ = filepath.WalkDir(full, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			addFile(key, path, info.Size(), info.ModTime())
			return nil
		})
	}
	var keys []string
	for k := range units {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []gcCandidate
	for _, k := range keys {
		u := units[k]
		if len(u.files) > 0 && u.newest.Before(cutoff) {
			out = append(out, u.files...)
		}
	}
	return out
}

func fmtBytes(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GiB", float64(n)/gb)
	case n >= mb:
		return fmt.Sprintf("%.2f MiB", float64(n)/mb)
	case n >= kb:
		return fmt.Sprintf("%.1f KiB", float64(n)/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
