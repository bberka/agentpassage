package main

import (
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/bberka/agentpassage/internal/descriptors"
)

// cmdFree lists the free model sources and whether each one is ready.
func cmdFree(args []string) error {
	if len(args) > 0 && args[0] != "list" && args[0] != "ls" {
		return fmt.Errorf("usage: apx free [list]")
	}
	_, cfg, _, reg, logs, err := loadRuntime(0, "", false)
	if err != nil {
		return err
	}
	defer logs.Close()
	printFreeSources(os.Stdout, descriptors.FreeSources(reg, cfg.Accounts))
	return nil
}

// printFreeSources writes one line per source: its ID, its state and its catch.
// Sources that need a key or an install say how to start them.
func printFreeSources(w io.Writer, rows []descriptors.FreeSourceStatus) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SOURCE\tSTATE\tCATCH")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Source.ID, r.State, r.Source.Catch)
		for _, m := range r.Models {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", m.ID, m.State, m.Note)
		}
	}
	_ = tw.Flush()
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Add a key source: apx add --kind api_key --backend <source>")
	fmt.Fprintln(w, "Add an agent source: apx install <agent>, then apx add --kind acp --backend <agent>")
	fmt.Fprintln(w, "Or pick one in the TUI with f on the Accounts or Dashboard screen.")
}
