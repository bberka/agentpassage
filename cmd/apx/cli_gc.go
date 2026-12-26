package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gc"
)

func cmdGC(args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	var opt gc.Options
	var useJSON bool
	fs.BoolVar(&opt.Apply, "apply", false, "delete matched files (default is dry-run)")
	fs.IntVar(&opt.SessionsDays, "sessions-days", 0, "prune apx session files older than N days (0 keeps all; breaks resume for pruned threads)")
	fs.BoolVar(&opt.CompressSessions, "compress-sessions", false, "gzip-compress uncompressed sessions/*.json files to compact .json.gz")
	fs.IntVar(&opt.KeepBackups, "keep-backups", 5, "keep the newest N dated config.toml backup files per prefix")
	fs.BoolVar(&opt.IncludeAgy, "include-agy", false, "also prune old conversation units under profiles/agy/*/.gemini/antigravity-cli/{conversations,brain}")
	fs.IntVar(&opt.AgyDays, "agy-days", 30, "age threshold in days for agy conversation/brain units")
	fs.BoolVar(&opt.PruneAgyOrphans, "prune-agy-orphans", false, "prune orphaned agy conversation/brain units not referenced by any apx session")
	fs.IntVar(&opt.AgyOrphanHours, "agy-orphan-hours", 24, "minimum age in hours before an unreferenced agy unit counts as an orphan")
	fs.BoolVar(&useJSON, "json", false, "print report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if opt.SessionsDays < 0 || opt.KeepBackups < 0 || opt.AgyDays < 0 || opt.AgyOrphanHours < 0 {
		return fmt.Errorf("days, hours, and keep counts must be >= 0")
	}

	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	rep := gc.Run(dataDir, opt, time.Now())

	if useJSON {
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
		fmt.Printf("  %-22s %6d file(s)  %10s%s\n", c.Category, c.Files, gc.FormatBytes(c.Bytes), extra)
	}
	if rep.Apply {
		fmt.Printf("Total: %d/%d file(s) removed, %s reclaimed (%d skipped/locked)\n",
			rep.Removed, rep.TotalFiles, gc.FormatBytes(rep.Reclaimed), rep.Failed)
		if rep.CompressedSessions > 0 {
			fmt.Printf("Compressed: %d session(s), saved %s\n", rep.CompressedSessions, gc.FormatBytes(rep.CompressedSaved))
		}
	} else {
		fmt.Printf("Total reclaimable: %d file(s), %s\n", rep.TotalFiles, gc.FormatBytes(rep.TotalBytes))
	}
	if rep.CompressHint != nil && rep.CompressHint.Files > 0 {
		fmt.Printf("\nHint: sessions/ has %d uncompressed .json file(s) (%s).\n",
			rep.CompressHint.Files, gc.FormatBytes(rep.CompressHint.Bytes))
		fmt.Println("      Pass --compress-sessions (and --apply) to gzip-compress them (~80% smaller, keeps resume).")
	}
	if rep.SessionsHint != nil && rep.SessionsHint.Files > 0 {
		fmt.Printf("\nHint: sessions/ has %d file(s) (%s) older than 30d.\n",
			rep.SessionsHint.Files, gc.FormatBytes(rep.SessionsHint.Bytes))
		fmt.Println("      Pass --sessions-days 30 (and --apply) to prune them (breaks resume for those threads).")
	}
	if rep.AgyOrphansHint != nil && rep.AgyOrphansHint.Files > 0 {
		fmt.Printf("\nHint: profiles/agy has %d orphaned file(s) (%s) not referenced by any apx session (older than %dh).\n",
			rep.AgyOrphansHint.Files, gc.FormatBytes(rep.AgyOrphansHint.Bytes), opt.AgyOrphanHours)
		fmt.Printf("      Re-run with --prune-agy-orphans --agy-orphan-hours %d (and --apply) to reclaim them safely.\n", opt.AgyOrphanHours)
	}
	if rep.AgyHint != nil && rep.AgyHint.Files > 0 {
		fmt.Printf("\nHint: profiles/agy has %d old file(s) (%s) in conversation/brain units older than %dd.\n",
			rep.AgyHint.Files, gc.FormatBytes(rep.AgyHint.Bytes), opt.AgyDays)
		fmt.Printf("      Re-run with --include-agy --agy-days %d (and --apply) to prune them.\n", opt.AgyDays)
	}
	return nil
}
