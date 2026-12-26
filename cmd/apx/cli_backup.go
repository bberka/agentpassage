package main

import (
	"fmt"
	"strings"

	"github.com/bberka/agentpassage/internal/backup"
	"github.com/bberka/agentpassage/internal/config"
)

const maxProfileFile = backup.MaxProfileFile

func backupSkipped(rel string, isDir bool, size int64, full bool) bool {
	return backup.Skipped(rel, isDir, size, full)
}

func backupData(dataDir, out string, full bool, extra map[string]string) (int, int, error) {
	return backup.Create(dataDir, out, full, extra)
}

func restoreData(dataDir, in string) (int, string, error) {
	return backup.Restore(dataDir, in)
}

func restoreDataSkipping(dataDir, in string) (int, int, string, error) {
	return backup.RestoreSkipping(dataDir, in)
}

func keyringSecrets(dataDir string) map[string]string {
	return backup.KeyringSecrets(dataDir)
}

func portServing(port int) bool {
	return backup.PortServing(port)
}

func cmdBackup(args []string) error {
	out, full := "", false
	for _, a := range args {
		switch {
		case a == "--full":
			full = true
		case !strings.HasPrefix(a, "-") && out == "":
			out = a
		default:
			return fmt.Errorf("unknown argument %q\nusage: apx backup <file.tar.gz> [--full]", a)
		}
	}
	if out == "" {
		return fmt.Errorf("usage: apx backup <file.tar.gz> [--full]")
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	n, links, err := backup.Create(dataDir, out, full, backup.KeyringSecrets(dataDir))
	if err != nil {
		return err
	}
	fmt.Printf("Backed up %d files to %s\n", n, out)
	fmt.Println("The file holds API keys, logins and chat text. Keep it private.")
	if links > 0 {
		fmt.Printf("Left out %d symlinks (such as skill folders linked from your home). They point at paths of this machine; link them again after a restore.\n", links)
	}
	if !full {
		fmt.Println("Agent profiles keep their logins and settings. Caches and files over 2 MB are left out; --full keeps everything.")
	}
	return nil
}

func cmdRestore(args []string) error {
	in, yes, force := "", false, false
	for _, a := range args {
		switch {
		case a == "--force":
			force = true
		case a == "--yes" || a == "-y":
			yes = true
		case !strings.HasPrefix(a, "-") && in == "":
			in = a
		default:
			return fmt.Errorf("unknown argument %q\nusage: apx restore <file.tar.gz> [--yes]", a)
		}
	}
	if in == "" {
		return fmt.Errorf("usage: apx restore <file.tar.gz> [--yes] [--force]")
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	if !force {
		port := config.DefaultPort
		if cfg, _, err := config.Load(dataDir); err == nil && cfg != nil && cfg.Server.Port > 0 {
			port = cfg.Server.Port
		}
		if backup.PortServing(port) {
			return fmt.Errorf("something is listening on 127.0.0.1:%d; stop apx first (apx service stop), or pass --force", port)
		}
	}
	if !yes && !confirmAction(fmt.Sprintf("Restore %s into %s? Stop apx first. Files that differ are moved to a restore-backup folder.", in, dataDir)) {
		fmt.Println("Cancelled.")
		return nil
	}
	n, skipped, saved, err := backup.RestoreSkipping(dataDir, in)
	if err != nil {
		return err
	}
	fmt.Printf("Restored %d files.\n", n)
	if skipped > 0 {
		fmt.Printf("Skipped %d files whose names Windows does not allow.\n", skipped)
	}
	if saved != "" {
		fmt.Println("Replaced files were moved to", saved)
	}
	fmt.Println("Restart apx to load the restored config.")
	return nil
}
