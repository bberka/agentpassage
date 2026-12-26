package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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
	Apply      bool                `json:"apply"`
	Categories []gcCategorySummary `json:"categories"`
	TotalFiles int                 `json:"total_files"`
	TotalBytes int64               `json:"total_bytes"`
	Removed    int                 `json:"removed"`
	Reclaimed  int64               `json:"reclaimed_bytes"`
	Failed     int                 `json:"failed"`
	AgyHint    *gcCategorySummary  `json:"agy_hint,omitempty"`
}

type gcOptions struct {
	Apply        bool
	SessionsDays int
	KeepBackups  int
	IncludeAgy   bool
	AgyDays      int
	JSON         bool
}

func cmdGC(args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	var opt gcOptions
	fs.BoolVar(&opt.Apply, "apply", false, "delete matched files (default is dry-run)")
	fs.IntVar(&opt.SessionsDays, "sessions-days", 30, "prune apx session files older than N days (0 skips)")
	fs.IntVar(&opt.KeepBackups, "keep-backups", 5, "keep the newest N dated config.toml backup/corrupt files")
	fs.BoolVar(&opt.IncludeAgy, "include-agy", false, "also prune old files under profiles/agy/*/.gemini/antigravity-cli/{conversations,brain}")
	fs.IntVar(&opt.AgyDays, "agy-days", 30, "age threshold in days for agy conversation/brain files")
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
	} else {
		fmt.Printf("Total reclaimable: %d file(s), %s\n", rep.TotalFiles, fmtBytes(rep.TotalBytes))
	}
	if rep.AgyHint != nil && rep.AgyHint.Files > 0 {
		fmt.Printf("\nHint: profiles/agy has %d old file(s) (%s) older than %dd in conversations/brain.\n",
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

	rep := gcReport{Apply: opt.Apply, AgyHint: agyHint}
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
	return rep
}

func collectStaleBinFiles(dataDir string) []gcCandidate {
	binDir := filepath.Join(dataDir, "bin")
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return nil
	}
	var out []gcCandidate
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".old") && !strings.HasPrefix(name, ".update_test") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, gcCandidate{
			Category: "bin-leftovers",
			Path:     filepath.Join(binDir, name),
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
	var items []backupItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "config.toml.bak-") && !strings.HasPrefix(name, "config.toml.corrupt-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, backupItem{
			path:    filepath.Join(dataDir, name),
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

func collectOldSessions(dataDir string, days int, now time.Time) []gcCandidate {
	sessDir := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return nil
	}
	cutoff := now.AddDate(0, 0, -days)
	tmpCutoff := now.Add(-time.Hour)
	var out []gcCandidate
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		info, err := e.Info()
		if err != nil {
			continue
		}
		switch {
		case strings.HasSuffix(name, ".tmp") && info.ModTime().Before(tmpCutoff):
			out = append(out, gcCandidate{
				Category: "session-temps",
				Path:     filepath.Join(sessDir, name),
				Bytes:    info.Size(),
			})
		case days > 0 && strings.HasSuffix(name, ".json") && info.ModTime().Before(cutoff):
			out = append(out, gcCandidate{
				Category: "sessions",
				Path:     filepath.Join(sessDir, name),
				Bytes:    info.Size(),
			})
		}
	}
	return out
}

func collectOldAgyFiles(dataDir string, days int, now time.Time) []gcCandidate {
	if days <= 0 {
		return nil
	}
	agyRoot := filepath.Join(dataDir, "profiles", "agy")
	accounts, err := os.ReadDir(agyRoot)
	if err != nil {
		return nil
	}
	cutoff := now.AddDate(0, 0, -days)
	var out []gcCandidate
	for _, acct := range accounts {
		if !acct.IsDir() {
			continue
		}
		cliDir := filepath.Join(agyRoot, acct.Name(), ".gemini", "antigravity-cli")
		// Leftover .tmp files at CLI root.
		if rootEntries, err := os.ReadDir(cliDir); err == nil {
			for _, e := range rootEntries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".tmp") {
					continue
				}
				info, err := e.Info()
				if err != nil || !info.ModTime().Before(now.Add(-time.Hour)) {
					continue
				}
				out = append(out, gcCandidate{
					Category: "agy-profiles",
					Path:     filepath.Join(cliDir, e.Name()),
					Bytes:    info.Size(),
				})
			}
		}
		for _, sub := range []string{"conversations", "brain"} {
			subDir := filepath.Join(cliDir, sub)
			_ = filepath.WalkDir(subDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				info, err := d.Info()
				if err != nil || !info.ModTime().Before(cutoff) {
					return nil
				}
				out = append(out, gcCandidate{
					Category: "agy-profiles",
					Path:     path,
					Bytes:    info.Size(),
				})
				return nil
			})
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
