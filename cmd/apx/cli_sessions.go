package main

import (
	"fmt"
	"strings"

	"github.com/bberka/agentpassage/internal/backup"
	"github.com/bberka/agentpassage/internal/config"
)

func exportSessions(dataDir, out string) (int, error) {
	return backup.ExportSessions(dataDir, out)
}

func importSessions(dataDir, file string, overwrite bool) (int, int, error) {
	return backup.ImportSessions(dataDir, file, overwrite)
}

func cmdExportSessions(args []string) error {
	out := ""
	for i := 0; i < len(args); i++ {
		if (args[i] == "--out" || args[i] == "-o") && i+1 < len(args) {
			i++
			out = args[i]
		} else if !strings.HasPrefix(args[i], "-") && out == "" {
			out = args[i]
		} else {
			return fmt.Errorf("unknown argument %q\nusage: apx export-sessions <file.json>", args[i])
		}
	}
	if out == "" {
		return fmt.Errorf("usage: apx export-sessions <file.json>")
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	n, err := backup.ExportSessions(dataDir, out)
	if err != nil {
		return err
	}
	fmt.Printf("Exported %d sessions to %s\n", n, out)
	fmt.Println("The file holds your conversation text. Keep it private.")
	return nil
}

func cmdImportSessions(args []string) error {
	in := ""
	overwrite := false
	for _, a := range args {
		switch {
		case a == "--overwrite":
			overwrite = true
		case !strings.HasPrefix(a, "-") && in == "":
			in = a
		default:
			return fmt.Errorf("unknown argument %q\nusage: apx import-sessions <file.json> [--overwrite]", a)
		}
	}
	if in == "" {
		return fmt.Errorf("usage: apx import-sessions <file.json> [--overwrite]")
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	added, skipped, err := backup.ImportSessions(dataDir, in, overwrite)
	if err != nil {
		return err
	}
	fmt.Printf("Imported %d sessions, skipped %d that are already here and as new or newer.\n", added, skipped)
	if skipped > 0 && !overwrite {
		fmt.Println("Use --overwrite to replace them.")
	}
	return nil
}
