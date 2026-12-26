package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

func readSessionFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".json.gz") {
		return raw, nil
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	return io.ReadAll(gr)
}

func marshalSessionGzip(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const sessionBackupVersion = 1

// sessionBackup is the file `apx export-sessions` writes.
type sessionBackup struct {
	Version    int                          `json:"version"`
	ExportedAt time.Time                    `json:"exported_at"`
	Sessions   []map[string]json.RawMessage `json:"sessions"`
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
	n, err := exportSessions(dataDir, out)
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
	added, skipped, err := importSessions(dataDir, in, overwrite)
	if err != nil {
		return err
	}
	fmt.Printf("Imported %d sessions, skipped %d that are already here and as new or newer.\n", added, skipped)
	if skipped > 0 && !overwrite {
		fmt.Println("Use --overwrite to replace them.")
	}
	return nil
}

// exportSessions writes every saved conversation to out. The agent's own
// session ID is left out: it only resolves on the machine that made it.
func exportSessions(dataDir, out string) (int, error) {
	sessDir := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(sessDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	picks := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.IsDir() || e.Name() == "index.json" {
			continue
		}
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".json.gz"):
			id := strings.TrimSuffix(name, ".json.gz")
			picks[id] = filepath.Join(sessDir, name)
		case strings.HasSuffix(name, ".json"):
			id := strings.TrimSuffix(name, ".json")
			if _, ok := picks[id]; !ok {
				picks[id] = filepath.Join(sessDir, name)
			}
		}
	}
	b := sessionBackup{Version: sessionBackupVersion, ExportedAt: time.Now().UTC(), Sessions: []map[string]json.RawMessage{}}
	for _, f := range picks {
		raw, err := readSessionFile(f)
		if err != nil {
			return 0, err
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || len(m["id"]) == 0 {
			continue
		}
		delete(m, "agent_session")
		b.Sessions = append(b.Sessions, m)
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := writeAtomic(out, func(w io.Writer) error { _, err := w.Write(data); return err }); err != nil {
		return 0, err
	}
	return len(b.Sessions), nil
}

// importSessions saves the conversations in file. Without overwrite, a
// conversation already here that is as new or newer is kept.
func importSessions(dataDir, file string, overwrite bool) (added, skipped int, err error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return 0, 0, err
	}
	var b sessionBackup
	if err := json.Unmarshal(raw, &b); err != nil {
		return 0, 0, fmt.Errorf("parse %s: %w", file, err)
	}
	if b.Version != sessionBackupVersion {
		return 0, 0, fmt.Errorf("%s is session backup version %d, expected %d", file, b.Version, sessionBackupVersion)
	}
	dir := filepath.Join(dataDir, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, 0, err
	}
	for _, m := range b.Sessions {
		var id string
		if json.Unmarshal(m["id"], &id) != nil || id == "" || id != filepath.Base(id) || strings.ContainsAny(id, `/\`) || id == "." || id == ".." {
			return added, skipped, fmt.Errorf("backup has a session with an unusable id %q", id)
		}
		delete(m, "agent_session")
		gzPath := filepath.Join(dir, id+".json.gz")
		jsonPath := filepath.Join(dir, id+".json")
		if !overwrite {
			keep := false
			for _, existing := range []string{gzPath, jsonPath} {
				if old, err := readSessionFile(existing); err == nil {
					if !incomingNewer(old, m) {
						keep = true
						break
					}
				}
			}
			if keep {
				skipped++
				continue
			}
		}
		data, err := marshalSessionGzip(m)
		if err != nil {
			return added, skipped, err
		}
		tmp, err := os.CreateTemp(dir, id+".*.tmp")
		if err != nil {
			return added, skipped, err
		}
		_, werr := tmp.Write(data)
		if cerr := tmp.Close(); werr == nil {
			werr = cerr
		}
		if werr == nil {
			werr = os.Rename(tmp.Name(), gzPath)
		}
		if werr != nil {
			_ = os.Remove(tmp.Name())
			return added, skipped, werr
		}
		_ = os.Remove(jsonPath)
		added++
	}
	return added, skipped, nil
}

func incomingNewer(existing []byte, incoming map[string]json.RawMessage) bool {
	var cur struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	var in struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if json.Unmarshal(existing, &cur) != nil {
		return true
	}
	if json.Unmarshal(incoming["updated_at"], &in.UpdatedAt) != nil {
		return false
	}
	return in.UpdatedAt.After(cur.UpdatedAt)
}
