package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

// backupSkipped names what a backup leaves out: the installed binary, logs,
// and files that are only locks, sockets, temporary or older backups.
func backupSkipped(rel string, withProfiles bool) bool {
	top := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
	switch top {
	case "bin", "logs":
		return true
	case "profiles":
		return !withProfiles
	}
	if strings.HasPrefix(top, "restore-backup-") {
		return true
	}
	base := filepath.Base(rel)
	return strings.HasSuffix(base, ".lock") || strings.HasSuffix(base, ".tmp") ||
		strings.HasSuffix(base, ".bak") || strings.Contains(base, ".bak.") ||
		strings.Contains(base, ".pre-") || strings.Contains(base, ".broken-") ||
		strings.Contains(base, ".before-")
}

func cmdBackup(args []string) error {
	out, withProfiles := "", false
	for _, a := range args {
		switch {
		case a == "--profiles":
			withProfiles = true
		case !strings.HasPrefix(a, "-") && out == "":
			out = a
		}
	}
	if out == "" {
		return fmt.Errorf("usage: apx backup <file.tar.gz> [--profiles]")
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	n, err := backupData(dataDir, out, withProfiles)
	if err != nil {
		return err
	}
	fmt.Printf("Backed up %d files to %s\n", n, out)
	fmt.Println("The file holds API keys, logins and chat text. Keep it private.")
	if !withProfiles {
		fmt.Println("Agent profiles (their own logins and sessions, often large) are left out. Add --profiles to include them.")
	}
	return nil
}

func cmdRestore(args []string) error {
	in, yes := "", false
	for _, a := range args {
		switch {
		case a == "--yes" || a == "-y":
			yes = true
		case !strings.HasPrefix(a, "-") && in == "":
			in = a
		}
	}
	if in == "" {
		return fmt.Errorf("usage: apx restore <file.tar.gz> [--yes]")
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	if !yes && !confirmAction(fmt.Sprintf("Restore %s into %s? Stop apx first. Files that differ are moved to a restore-backup folder.", in, dataDir)) {
		fmt.Println("Cancelled.")
		return nil
	}
	n, saved, err := restoreData(dataDir, in)
	if err != nil {
		return err
	}
	fmt.Printf("Restored %d files.\n", n)
	if saved != "" {
		fmt.Println("Replaced files were moved to", saved)
	}
	fmt.Println("Restart apx to load the restored config.")
	return nil
}

// backupData writes the data directory to a gzip tar at out.
func backupData(dataDir, out string, withProfiles bool) (int, error) {
	absOut, _ := filepath.Abs(out)
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	count := 0
	walkErr := filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dataDir, p)
		if err != nil || rel == "." {
			return err
		}
		if backupSkipped(rel, withProfiles) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if abs, _ := filepath.Abs(p); abs == absOut {
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil // directories are recreated on restore; links and sockets are skipped
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: filepath.ToSlash(rel), Mode: 0o600, Size: info.Size(), ModTime: info.ModTime(), Typeflag: tar.TypeReg}
		if info.Mode()&0o100 != 0 {
			hdr.Mode = 0o700
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := io.CopyN(tw, src, info.Size()); err != nil {
			return err
		}
		count++
		return nil
	})
	if walkErr != nil {
		return 0, walkErr
	}
	if err := tw.Close(); err != nil {
		return 0, err
	}
	if err := gz.Close(); err != nil {
		return 0, err
	}
	return count, f.Close()
}

// restoreData unpacks a backup into dataDir. A file that exists and differs is
// moved into restore-backup-<time>/ first. Names that leave dataDir are refused.
func restoreData(dataDir, in string) (int, string, error) {
	f, err := os.Open(in)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, "", fmt.Errorf("%s is not a backup: %w", in, err)
	}
	tr := tar.NewReader(gz)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return 0, "", err
	}
	saveDir := filepath.Join(dataDir, "restore-backup-"+time.Now().Format("20060102-150405"))
	count, usedSave := 0, false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, "", err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.FromSlash(hdr.Name)
		if filepath.IsAbs(name) || name != filepath.Clean(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return count, "", fmt.Errorf("backup has an unsafe path %q", hdr.Name)
		}
		dest := filepath.Join(dataDir, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return count, "", err
		}
		if st, err := os.Lstat(dest); err == nil {
			if !st.Mode().IsRegular() {
				return count, "", fmt.Errorf("%s is not a regular file; move it away first", dest)
			}
			old, _ := os.ReadFile(dest)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(saveDir, name)), 0o700); err != nil {
				return count, "", err
			}
			if err := os.WriteFile(filepath.Join(saveDir, name), old, 0o600); err != nil {
				return count, "", err
			}
			usedSave = true
		}
		tmp, err := os.CreateTemp(filepath.Dir(dest), ".restore-*.tmp")
		if err != nil {
			return count, "", err
		}
		_, cerr := io.Copy(tmp, tr)
		if e := tmp.Close(); cerr == nil {
			cerr = e
		}
		if cerr == nil {
			cerr = os.Chmod(tmp.Name(), os.FileMode(hdr.Mode)&0o700|0o600)
		}
		if cerr == nil {
			cerr = os.Rename(tmp.Name(), dest)
		}
		if cerr != nil {
			_ = os.Remove(tmp.Name())
			return count, "", cerr
		}
		count++
	}
	if !usedSave {
		saveDir = ""
	}
	return count, saveDir, nil
}
