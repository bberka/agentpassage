package gc

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	lockFileName = "gc.lock"
	lockStaleAge = 30 * time.Minute
)

// Candidate is a single file matched for removal or compression.
type Candidate struct {
	Category string
	Path     string
	Bytes    int64
}

// CategorySummary aggregates counts and bytes for one GC category.
type CategorySummary struct {
	Category string `json:"category"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	Removed  int    `json:"removed,omitempty"`
	Failed   int    `json:"failed,omitempty"`
}

// Report is the result of a dry-run or applied garbage-collection pass.
type Report struct {
	Apply              bool              `json:"apply"`
	Categories         []CategorySummary `json:"categories"`
	TotalFiles         int               `json:"total_files"`
	TotalBytes         int64             `json:"total_bytes"`
	Removed            int               `json:"removed"`
	Reclaimed          int64             `json:"reclaimed_bytes"`
	Failed             int               `json:"failed"`
	CompressedSessions int               `json:"compressed_sessions,omitempty"`
	CompressedSaved    int64             `json:"compressed_saved_bytes,omitempty"`
	CompressHint       *CategorySummary  `json:"compress_hint,omitempty"`
	SessionsHint       *CategorySummary  `json:"sessions_hint,omitempty"`
	AgyHint            *CategorySummary  `json:"agy_hint,omitempty"`
	AgyOrphansHint     *CategorySummary  `json:"agy_orphans_hint,omitempty"`
}

// Options controls which categories Run inspects, removes, or compresses.
type Options struct {
	Apply            bool
	SessionsDays     int
	CompressSessions bool
	KeepBackups      int
	IncludeAgy       bool
	AgyDays          int
	PruneAgyOrphans  bool
	AgyOrphanHours   int
	SkipHints        bool
}

// RunSafeLocked acquires dataDir/gc.lock and runs an applied pass limited to
// zero-risk categories (bin-leftovers, dated config-backups past keepBackups,
// stale session *.tmp files, and unreferenced agy units older than
// orphanAgeHours). It fails closed on unreadable sessions and returns
// (Report{}, false) if another process holds gc.lock.
func RunSafeLocked(dataDir string, orphanAgeHours, keepBackups int, now time.Time) (Report, bool) {
	release, ok := tryAcquireLock(dataDir, now)
	if !ok {
		return Report{}, false
	}
	defer release()
	if orphanAgeHours <= 0 {
		orphanAgeHours = 24
	}
	if keepBackups <= 0 {
		keepBackups = 5
	}
	rep := Run(dataDir, Options{
		Apply:           true,
		KeepBackups:     keepBackups,
		PruneAgyOrphans: true,
		AgyOrphanHours:  orphanAgeHours,
		SkipHints:       true,
	}, now)
	return rep, true
}

func tryAcquireLock(dataDir string, now time.Time) (func(), bool) {
	if dataDir == "" {
		return func() {}, true
	}
	lockPath := filepath.Join(dataDir, lockFileName)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, false
	}
	tryCreate := func() (func(), bool) {
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, false
		}
		_, _ = fmt.Fprintf(lf, "%d %s\n", os.Getpid(), now.UTC().Format(time.RFC3339))
		_ = lf.Close()
		return func() { _ = os.Remove(lockPath) }, true
	}
	if rel, ok := tryCreate(); ok {
		return rel, true
	}
	if info, err := os.Stat(lockPath); err == nil && now.Sub(info.ModTime()) > lockStaleAge {
		_ = os.Remove(lockPath)
		return tryCreate()
	}
	return nil, false
}

// Run inspects dataDir and optionally deletes/compresses matched files.
func Run(dataDir string, opt Options, now time.Time) Report {
	var cands []Candidate
	cands = append(cands, collectStaleBinFiles(dataDir)...)
	cands = append(cands, collectOldBackups(dataDir, opt.KeepBackups)...)
	cands = append(cands, collectOldSessions(dataDir, opt.SessionsDays, now)...)

	var sessionsHint *CategorySummary
	if !opt.SkipHints && opt.SessionsDays == 0 {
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
			sessionsHint = &CategorySummary{Category: "sessions", Files: n, Bytes: sz}
		}
	}

	orphanHours := opt.AgyOrphanHours
	if orphanHours == 0 && !opt.PruneAgyOrphans {
		orphanHours = 24
	}
	wantOldAgy := opt.IncludeAgy || (!opt.SkipHints && opt.AgyDays > 0)
	wantOrphans := opt.PruneAgyOrphans || !opt.SkipHints
	agyDays := 0
	if wantOldAgy {
		agyDays = opt.AgyDays
	}
	if !wantOrphans {
		orphanHours = -1
	}

	// Single directory pass across profiles/agy/* for both age and orphan sets.
	agyCands, orphanCands := collectAgyUnitsBoth(dataDir, agyDays, orphanHours, now)

	var agyHint *CategorySummary
	if opt.IncludeAgy {
		cands = append(cands, agyCands...)
	} else if !opt.SkipHints && len(agyCands) > 0 {
		var total int64
		for _, c := range agyCands {
			total += c.Bytes
		}
		agyHint = &CategorySummary{
			Category: "agy-profiles",
			Files:    len(agyCands),
			Bytes:    total,
		}
	}

	var agyOrphansHint *CategorySummary
	if opt.PruneAgyOrphans {
		seen := make(map[string]bool, len(cands))
		for _, c := range cands {
			seen[c.Path] = true
		}
		for _, c := range orphanCands {
			if !seen[c.Path] {
				cands = append(cands, c)
				seen[c.Path] = true
			}
		}
	} else if !opt.SkipHints && len(orphanCands) > 0 {
		var total int64
		for _, c := range orphanCands {
			total += c.Bytes
		}
		agyOrphansHint = &CategorySummary{
			Category: "agy-orphans",
			Files:    len(orphanCands),
			Bytes:    total,
		}
	}

	rep := Report{
		Apply:          opt.Apply,
		SessionsHint:   sessionsHint,
		AgyHint:        agyHint,
		AgyOrphansHint: agyOrphansHint,
	}
	byCat := make(map[string]*CategorySummary)
	var order []string
	var removedParents []string
	for _, c := range cands {
		cs, ok := byCat[c.Category]
		if !ok {
			cs = &CategorySummary{Category: c.Category}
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
				if c.Category == "agy-profiles" || c.Category == "agy-orphans" {
					removedParents = append(removedParents, filepath.Dir(c.Path))
				}
			}
		}
	}
	if opt.Apply && len(removedParents) > 0 {
		pruneEmptyBrainDirs(dataDir, removedParents)
	}
	for _, name := range order {
		rep.Categories = append(rep.Categories, *byCat[name])
	}

	if opt.CompressSessions || !opt.SkipHints {
		toCompress := collectUncompressedSessions(dataDir, cands)
		if opt.CompressSessions && len(toCompress) > 0 {
			cs := CategorySummary{Category: "sessions-compress", Files: len(toCompress)}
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
		} else if !opt.SkipHints && !opt.CompressSessions && len(toCompress) > 0 {
			var total int64
			for _, c := range toCompress {
				total += c.Bytes
			}
			rep.CompressHint = &CategorySummary{Category: "sessions-compress", Files: len(toCompress), Bytes: total}
		}
	}
	return rep
}

func collectUncompressedSessions(dataDir string, deleting []Candidate) []Candidate {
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
	var out []Candidate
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
		out = append(out, Candidate{Category: "sessions-compress", Path: full, Bytes: info.Size()})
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

func collectStaleBinFiles(dataDir string) []Candidate {
	binDir := filepath.Join(dataDir, "bin")
	if isSymlink(binDir) {
		return nil
	}
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return nil
	}
	var out []Candidate
	for _, e := range entries {
		if !e.Type().IsRegular() || !isStaleBinName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Candidate{
			Category: "bin-leftovers",
			Path:     filepath.Join(binDir, e.Name()),
			Bytes:    info.Size(),
		})
	}
	return out
}

func collectOldBackups(dataDir string, keep int) []Candidate {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return nil
	}
	type backupItem struct {
		path    string
		size    int64
		modTime time.Time
	}
	collectPrefix := func(prefix string) []Candidate {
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
		var out []Candidate
		for _, it := range items[keep:] {
			out = append(out, Candidate{
				Category: "config-backups",
				Path:     it.path,
				Bytes:    it.size,
			})
		}
		return out
	}
	var out []Candidate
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

func collectOldSessions(dataDir string, days int, now time.Time) []Candidate {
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
	var out []Candidate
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
			out = append(out, Candidate{
				Category: "session-temps",
				Path:     fullPath,
				Bytes:    info.Size(),
			})
		case days > 0 && name != "index.json" && (strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.gz")) && info.ModTime().Before(cutoff):
			if sessionUpdatedAt(fullPath, info.ModTime()).Before(cutoff) {
				out = append(out, Candidate{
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

// collectReferencedAgentSessions reads every apx session file and returns all
// agent_session.session_id values. If sessions/ exists and cannot be listed, or
// if any session file fails to read/parse, ok is false so orphan pruning fails
// closed rather than deleting live sessions.
func collectReferencedAgentSessions(dataDir string) (map[string]bool, bool) {
	sessDir := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]bool), true
		}
		return nil, false
	}
	ids := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir() || e.Name() == "index.json" {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".json.gz") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(sessDir, name))
		if err != nil {
			return nil, false
		}
		if strings.HasSuffix(name, ".json.gz") {
			gr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil, false
			}
			raw, err = io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				return nil, false
			}
		}
		var hdr struct {
			AgentSession *struct {
				SessionID string `json:"session_id"`
			} `json:"agent_session"`
		}
		if json.Unmarshal(raw, &hdr) != nil {
			return nil, false
		}
		if hdr.AgentSession != nil && hdr.AgentSession.SessionID != "" {
			ids[hdr.AgentSession.SessionID] = true
		}
	}
	return ids, true
}

// collectAgyUnitsBoth walks profiles/agy/*/.gemini/antigravity-cli once and
// returns both age-matched candidates (agyDays > 0) and orphaned candidates
// (orphanHours >= 0, fail-closed when sessions cannot be read).
func collectAgyUnitsBoth(dataDir string, agyDays, orphanHours int, now time.Time) (oldOut, orphanOut []Candidate) {
	wantOld := agyDays > 0
	var refIDs map[string]bool
	wantOrphan := false
	if orphanHours >= 0 {
		refIDs, wantOrphan = collectReferencedAgentSessions(dataDir)
	}
	if !wantOld && !wantOrphan {
		return nil, nil
	}

	agyRoot := filepath.Join(dataDir, "profiles", "agy")
	if isSymlink(filepath.Join(dataDir, "profiles")) || isSymlink(agyRoot) {
		return nil, nil
	}
	accounts, err := os.ReadDir(agyRoot)
	if err != nil {
		return nil, nil
	}

	var oldCutoff, orphanCutoff time.Time
	if wantOld {
		oldCutoff = now.AddDate(0, 0, -agyDays)
	}
	if wantOrphan {
		orphanCutoff = now.Add(-time.Duration(orphanHours) * time.Hour)
	}
	tmpCutoff := now.Add(-time.Hour)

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
		if wantOld {
			if rootEntries, err := os.ReadDir(cliDir); err == nil {
				for _, e := range rootEntries {
					if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".tmp") {
						continue
					}
					info, err := e.Info()
					if err != nil || !info.ModTime().Before(tmpCutoff) {
						continue
					}
					oldOut = append(oldOut, Candidate{
						Category: "agy-profiles",
						Path:     filepath.Join(cliDir, e.Name()),
						Bytes:    info.Size(),
					})
				}
			}
		}

		for _, sub := range []string{"conversations", "brain"} {
			dir := filepath.Join(cliDir, sub)
			if _, ok := safeRealSubdir(agyRoot, dir); !ok {
				continue
			}
			oldU, orphanU := collectGroupedUnitsBoth(dir, wantOld, oldCutoff, wantOrphan, orphanCutoff, refIDs)
			oldOut = append(oldOut, oldU...)
			orphanOut = append(orphanOut, orphanU...)
		}
	}
	return oldOut, orphanOut
}

func pruneEmptyBrainDirs(dataDir string, dirs []string) {
	agyRoot := filepath.Join(dataDir, "profiles", "agy")
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		cur := filepath.Clean(d)
		for range 4 {
			if seen[cur] {
				break
			}
			seen[cur] = true
			if filepath.Base(cur) == "brain" || filepath.Base(cur) == "conversations" {
				break
			}
			if !strings.Contains(filepath.ToSlash(cur), "/.gemini/antigravity-cli/brain/") {
				break
			}
			if _, ok := safeRealSubdir(agyRoot, cur); !ok {
				break
			}
			if err := os.Remove(cur); err != nil {
				break
			}
			cur = filepath.Dir(cur)
		}
	}
}

func collectGroupedUnitsBoth(
	baseDir string,
	wantOld bool, oldCutoff time.Time,
	wantOrphan bool, orphanCutoff time.Time,
	refIDs map[string]bool,
) (oldOut, orphanOut []Candidate) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil, nil
	}
	type fileEntry struct {
		path string
		size int64
	}
	type unit struct {
		id     string
		newest time.Time
		files  []fileEntry
	}
	units := make(map[string]*unit)
	addFile := func(key, unitID, path string, size int64, modTime time.Time) {
		u, ok := units[key]
		if !ok {
			u = &unit{id: unitID}
			units[key] = u
		}
		if modTime.After(u.newest) {
			u.newest = modTime
		}
		u.files = append(u.files, fileEntry{path: path, size: size})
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
			stem := convStem(e.Name())
			addFile("f:"+stem, stem, full, info.Size(), info.ModTime())
			continue
		}
		if !e.IsDir() {
			continue
		}
		unitID := e.Name()
		key := "d:" + unitID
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
			addFile(key, unitID, path, info.Size(), info.ModTime())
			return nil
		})
	}
	keys := make([]string, 0, len(units))
	for k := range units {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		u := units[k]
		if len(u.files) == 0 {
			continue
		}
		if wantOld && u.newest.Before(oldCutoff) {
			for _, f := range u.files {
				oldOut = append(oldOut, Candidate{Category: "agy-profiles", Path: f.path, Bytes: f.size})
			}
		}
		if wantOrphan && !refIDs[u.id] && u.newest.Before(orphanCutoff) {
			for _, f := range u.files {
				orphanOut = append(orphanOut, Candidate{Category: "agy-orphans", Path: f.path, Bytes: f.size})
			}
		}
	}
	return oldOut, orphanOut
}

// FormatBytes formats a byte count into a short human-readable string.
func FormatBytes(n int64) string {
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
