package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/procutil"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/zalando/go-keyring"
)

// maxProfileFile is the largest file a lean backup takes from profiles/.
const maxProfileFile = 2 << 20

// leanSkipDirs are profile folders that hold caches, downloads or tool
// installs, never logins.
var leanSkipDirs = map[string]bool{
	"cache": true, ".cache": true, "logs": true, "log": true, "tmp": true, "go": true,
	"downloads": true, "node_modules": true, ".local": true, ".npm": true, ".rustup": true,
	".cargo": true, "playwright": true, "ms-playwright": true,
}

// backupSkipped names what a backup leaves out: the installed binary, logs,
// and files that are only locks, sockets, temporary or older backups. Inside
// profiles/ a lean backup also leaves out caches and files over 2 MB, which
// keeps the logins and drops the bulk. full keeps everything there.
func backupSkipped(rel string, isDir bool, size int64, full bool) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	top := parts[0]
	switch top {
	case "bin", "logs":
		return true
	}
	if strings.HasPrefix(top, "restore-backup-") {
		return true
	}
	if top == "profiles" && !full {
		for _, p := range parts[1:] {
			if leanSkipDirs[strings.ToLower(p)] {
				return true
			}
		}
		if !isDir && size > maxProfileFile {
			return true
		}
	}
	base := filepath.Base(rel)
	return strings.HasSuffix(base, ".lock") || strings.HasSuffix(base, ".tmp") || strings.Contains(base, ".tmp.") ||
		strings.HasSuffix(base, ".bak") || strings.Contains(base, ".bak.") ||
		strings.Contains(base, ".pre-") || strings.Contains(base, ".broken-") ||
		strings.Contains(base, ".before-")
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
	n, links, err := backupData(dataDir, out, full, keyringSecrets(dataDir))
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
		if portServing(port) {
			return fmt.Errorf("something is listening on 127.0.0.1:%d; stop apx first (apx service stop), or pass --force", port)
		}
	}
	if !yes && !confirmAction(fmt.Sprintf("Restore %s into %s? Stop apx first. Files that differ are moved to a restore-backup folder.", in, dataDir)) {
		fmt.Println("Cancelled.")
		return nil
	}
	n, skipped, saved, err := restoreDataSkipping(dataDir, in)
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

// writeAtomic writes out through a private temporary file in the same folder
// and renames it into place, so a failed run never leaves half a file or
// keeps a looser mode from an older file at that path.
func writeAtomic(out string, write func(io.Writer) error) error {
	dir := filepath.Dir(out)
	tmp, err := os.CreateTemp(dir, ".apx-backup-*.tmp")
	if err != nil {
		return err
	}
	werr := write(tmp)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), out)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
	}
	return werr
}

// backupData writes the data directory to a gzip tar at out.
func backupData(dataDir, out string, full bool, extra map[string]string) (int, int, error) {
	merged := map[string]string{}
	switch raw, err := os.ReadFile(filepath.Join(dataDir, "secrets.json")); {
	case err == nil:
		if err := json.Unmarshal(raw, &merged); err != nil {
			return 0, 0, fmt.Errorf("read secrets.json: %w", err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return 0, 0, fmt.Errorf("read secrets.json: %w", err)
	}
	maps.Copy(merged, extra)
	count, links := 0, 0
	err := writeAtomic(out, func(w io.Writer) error {
		gz := gzip.NewWriter(w)
		tw := tar.NewWriter(gz)
		walkErr := filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dataDir, p)
			if err != nil || rel == "." {
				return err
			}
			var size int64
			if !d.IsDir() {
				if info, err := d.Info(); err == nil {
					size = info.Size()
				}
			}
			if backupSkipped(rel, d.IsDir(), size, full) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if rel == "secrets.json" {
				return nil // written below, merged with the keyring
			}
			if d.Type()&fs.ModeSymlink != 0 {
				links++ // a link points at a path of this machine, so it is not kept
				return nil
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil // directories are recreated on restore; sockets are skipped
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
			return walkErr
		}
		if len(merged) > 0 {
			raw, err := json.MarshalIndent(merged, "", "  ")
			if err != nil {
				return err
			}
			if err := tw.WriteHeader(&tar.Header{Name: "secrets.json", Mode: 0o600, Size: int64(len(raw)), ModTime: time.Now(), Typeflag: tar.TypeReg}); err != nil {
				return err
			}
			if _, err := tw.Write(raw); err != nil {
				return err
			}
			count++
		}
		if err := tw.Close(); err != nil {
			return err
		}
		return gz.Close()
	})
	if err != nil {
		return 0, 0, err
	}
	return count, links, nil
}

// restoreData unpacks a backup into dataDir. A file that exists and differs is
// moved into restore-backup-<time>/ first. Names that leave dataDir are refused.
func restoreData(dataDir, in string) (int, string, error) {
	n, _, saved, err := restoreDataSkipping(dataDir, in)
	return n, saved, err
}

// rejectSymlinkedParents fails when a folder between root and dir is a
// symlink, which would send a write outside root.
func rejectSymlinkedParents(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return err
	}
	cur := root
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; move it away first", cur)
		}
	}
	return nil
}

// restoreDataSkipping also returns how many files it could not place because
// their names are not valid on this system.
func restoreDataSkipping(dataDir, in string) (int, int, string, error) {
	f, err := os.Open(in)
	if err != nil {
		return 0, 0, "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, 0, "", fmt.Errorf("%s is not a backup: %w", in, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return 0, 0, "", err
	}
	saveDir := filepath.Join(dataDir, "restore-backup-"+time.Now().Format("20060102-150405"))
	count, skipped, usedSave := 0, 0, false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, skipped, "", err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.FromSlash(hdr.Name)
		if !filepath.IsLocal(name) || name != filepath.Clean(name) {
			return count, skipped, "", fmt.Errorf("backup has an unsafe path %q", hdr.Name)
		}
		if runtime.GOOS == "windows" && strings.ContainsAny(hdr.Name, `<>:"|?*`) {
			skipped++
			continue
		}
		dest := filepath.Join(dataDir, name)
		if err := rejectSymlinkedParents(dataDir, filepath.Dir(dest)); err != nil {
			return count, skipped, "", err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return count, skipped, "", err
		}
		tmp, err := os.CreateTemp(filepath.Dir(dest), ".restore-*.tmp")
		if err != nil {
			return count, skipped, "", err
		}
		_, cerr := io.Copy(tmp, tr)
		if e := tmp.Close(); cerr == nil {
			cerr = e
		}
		if cerr == nil {
			cerr = os.Chmod(tmp.Name(), os.FileMode(hdr.Mode)&0o700|0o600)
		}
		if cerr == nil {
			// The file being replaced is moved, not copied, so nothing is read
			// into memory and a failure leaves it where it was.
			if st, err := os.Lstat(dest); err == nil {
				if !st.Mode().IsRegular() {
					cerr = fmt.Errorf("%s is not a regular file; move it away first", dest)
				} else if kept := filepath.Join(saveDir, name); fileMissing(kept) {
					if cerr = os.MkdirAll(filepath.Dir(kept), 0o700); cerr == nil {
						cerr = os.Rename(dest, kept)
					}
					usedSave = usedSave || cerr == nil
				}
			}
		}
		if cerr == nil {
			cerr = os.Rename(tmp.Name(), dest)
		}
		if cerr != nil {
			_ = os.Remove(tmp.Name())
			return count, skipped, "", cerr
		}
		count++
	}
	if err := gz.Close(); err != nil {
		return count, skipped, "", fmt.Errorf("%s is damaged: %w", in, err)
	}
	if !usedSave {
		saveDir = ""
	}
	return count, skipped, saveDir, nil
}

func fileMissing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// keyringSecrets reads apx's API keys from wherever they live: the OS keychain
// or secrets.json. It reads each configured account, and on Linux also every
// keychain entry apx or its older name (acpx) ever wrote, such as keys of
// accounts that were deleted since. Reads never write to the keychain.
func keyringSecrets(dataDir string) map[string]string {
	out := map[string]string{}
	store := secrets.New(dataDir)
	if cfg, _, err := config.Load(dataDir); err == nil && cfg != nil {
		for _, a := range cfg.Accounts {
			if v, err := store.Get(a.ID); err == nil && v != "" {
				out[a.ID] = v
			}
		}
	}
	if store.UsingFileFallback() {
		return out // keychain off (APX_NO_KEYRING) or unusable
	}
	for _, svc := range []string{"agentpassage", "acpx"} {
		for _, id := range keyringUsers(svc) {
			if _, ok := out[id]; ok {
				continue
			}
			if v, err := keyring.Get(svc, id); err == nil && v != "" {
				out[id] = v
			}
		}
	}
	return out
}

// keyringUsers lists the account names stored under a keychain service.
// Only the Linux Secret Service can be listed; elsewhere it returns nothing
// and the configured accounts are all that is backed up.
func keyringUsers(service string) []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	path, err := exec.LookPath("secret-tool")
	if err != nil {
		return nil
	}
	raw, err := procutil.HideWindow(exec.Command(path, "search", "--all", "service", service)).CombinedOutput()
	if err != nil {
		return nil
	}
	var ids []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "attribute.username = "); ok && strings.TrimSpace(v) != "" {
			ids = append(ids, strings.TrimSpace(v))
		}
	}
	return ids
}

// portServing reports whether something accepts connections on the loopback
// port, which is how a running apx shows itself.
func portServing(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}
