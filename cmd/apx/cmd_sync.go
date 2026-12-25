package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/profilesync"
	"github.com/bberka/agentpassage/internal/sharing"
)

func registerProfileSyncHook() {
	config.OnProfileCreated = func(dataDir, backend, profileDir string) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return
		}
		var off []string
		if dataDir != "" {
			if choices, err := sharing.Load(dataDir); err == nil {
				off = choices.SkillsOff
			}
		}
		_, _ = profilesync.SyncProfile(profilesync.Options{
			DataDir:   dataDir,
			Home:      home,
			SkillsOff: off,
		}, backend, profileDir)
	}
}

func cmdSync(args []string) error {
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return runSyncCommand(args, dataDir, home, os.Stdout)
}

func runSyncCommand(args []string, dataDir, home string, out io.Writer) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	check := fs.Bool("check", false, "detect drift without making any changes")
	jsonOut := fs.Bool("json", false, "print machine-readable JSON output")
	profilesOnly := fs.Bool("profiles-only", false, "only sync apx profiles, skip host harness links")
	codexSkills := fs.Bool("codex-skills", false, "also link ~/.agents/skills into codex profiles (preserving .system)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var off []string
	if choices, err := sharing.Load(dataDir); err == nil {
		off = choices.SkillsOff
	}

	res, err := profilesync.SyncAll(profilesync.Options{
		DataDir:      dataDir,
		Home:         home,
		Check:        *check,
		ProfilesOnly: *profilesOnly,
		CodexSkills:  *codexSkills,
		SkillsOff:    off,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
		if *check && res.Drift > 0 {
			return fmt.Errorf("%d item(s) out of sync", res.Drift)
		}
		return nil
	}

	var linked, backedUp, pruned, okCount, skipped int
	for _, a := range res.Actions {
		switch a.Status {
		case profilesync.StatusOK:
			okCount++
			if a.Detail != "" {
				fmt.Fprintf(out, "OK         %s (%s)\n", a.Path, a.Detail)
			} else {
				fmt.Fprintf(out, "OK         %s\n", a.Path)
			}
		case profilesync.StatusLinked:
			linked++
			fmt.Fprintf(out, "LINKED     %s -> %s\n", a.Path, a.Target)
		case profilesync.StatusBackedUp:
			backedUp++
			fmt.Fprintf(out, "BACKED UP  %s -> %s\n", a.Path, a.Backup)
			fmt.Fprintf(out, "LINKED     %s -> %s\n", a.Path, a.Target)
		case profilesync.StatusPruned:
			pruned++
			fmt.Fprintf(out, "PRUNED     %s\n", a.Path)
		case profilesync.StatusDrift:
			fmt.Fprintf(out, "DRIFT      %s (%s)\n", a.Path, a.Detail)
		case profilesync.StatusSkipped:
			skipped++
			fmt.Fprintf(out, "SKIPPED    %s (%s)\n", a.Path, a.Detail)
		}
	}

	if *check {
		if res.Drift > 0 {
			fmt.Fprintf(out, "\n%d item(s) out of sync. Run `apx sync` to repair.\n", res.Drift)
			return fmt.Errorf("%d item(s) out of sync", res.Drift)
		}
		fmt.Fprintln(out, "\nAll profiles are in sync.")
		return nil
	}

	var parts []string
	if linked > 0 {
		parts = append(parts, fmt.Sprintf("%d linked", linked))
	}
	if backedUp > 0 {
		parts = append(parts, fmt.Sprintf("%d backed up", backedUp))
	}
	if pruned > 0 {
		parts = append(parts, fmt.Sprintf("%d pruned", pruned))
	}
	if okCount > 0 {
		parts = append(parts, fmt.Sprintf("%d ok", okCount))
	}
	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", skipped))
	}
	if len(parts) == 0 {
		fmt.Fprintln(out, "Nothing to sync.")
		return nil
	}
	fmt.Fprintf(out, "\nSync complete: %s.\n", strings.Join(parts, ", "))
	return nil
}
