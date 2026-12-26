package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"
)

const (
	sharedQuotaFile      = "quota.json"
	sharedQuotaLockFile  = "quota.lock"
	sharedQuotaFreshTTL  = 4 * time.Minute
	sharedQuotaLockStale = 2 * time.Minute
)

type sharedQuotaDisk struct {
	UpdatedAt time.Time               `json:"updated_at"`
	Accounts  map[string]AccountQuota `json:"accounts"`
}

func (f *Fetcher) sharedCachePath() string {
	if f.dataDir == "" {
		return ""
	}
	return filepath.Join(f.dataDir, sharedQuotaFile)
}

func (f *Fetcher) sharedLockPath() string {
	if f.dataDir == "" {
		return ""
	}
	return filepath.Join(f.dataDir, sharedQuotaLockFile)
}

func readSharedQuotaDisk(path string) (sharedQuotaDisk, bool) {
	if path == "" {
		return sharedQuotaDisk{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return sharedQuotaDisk{}, false
	}
	var disk sharedQuotaDisk
	if json.Unmarshal(raw, &disk) != nil || disk.Accounts == nil {
		return sharedQuotaDisk{}, false
	}
	return disk, true
}

func (f *Fetcher) loadSharedCache() (time.Time, bool) {
	disk, ok := readSharedQuotaDisk(f.sharedCachePath())
	if !ok {
		return time.Time{}, false
	}
	f.mu.Lock()
	for id, q := range disk.Accounts {
		if cur, exists := f.cache[id]; !exists || q.CheckedAt.After(cur.CheckedAt) {
			f.cache[id] = q
		}
	}
	if disk.UpdatedAt.After(f.updatedAt) {
		f.updatedAt = disk.UpdatedAt
	}
	f.mu.Unlock()
	return disk.UpdatedAt, true
}

func (f *Fetcher) saveSharedCache() {
	path := f.sharedCachePath()
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	// Merge with any newer entries written by another apx process.
	merged := make(map[string]AccountQuota)
	updatedAt := time.Time{}
	if disk, ok := readSharedQuotaDisk(path); ok {
		maps.Copy(merged, disk.Accounts)
		updatedAt = disk.UpdatedAt
	}
	f.mu.RLock()
	for id, q := range f.cache {
		if cur, exists := merged[id]; !exists || !q.CheckedAt.Before(cur.CheckedAt) {
			merged[id] = q
		}
	}
	if f.updatedAt.After(updatedAt) {
		updatedAt = f.updatedAt
	}
	f.mu.RUnlock()

	raw, err := json.Marshal(sharedQuotaDisk{
		UpdatedAt: updatedAt,
		Accounts:  merged,
	})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, sharedQuotaFile+".*.tmp")
	if err != nil {
		return
	}
	_, err = tmp.Write(raw)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
}

func (f *Fetcher) tryAcquireSweepLock() (func(), bool) {
	lockPath := f.sharedLockPath()
	if lockPath == "" {
		return func() {}, true
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return func() {}, true
	}
	for attempt := range 2 {
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(lf, "%d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
			_ = lf.Close()
			return func() { _ = os.Remove(lockPath) }, true
		}
		if !os.IsExist(err) {
			return func() {}, true
		}
		if attempt == 0 {
			if info, serr := os.Stat(lockPath); serr == nil && time.Since(info.ModTime()) > sharedQuotaLockStale {
				_ = os.Remove(lockPath)
				continue
			}
		}
		return nil, false
	}
	return nil, false
}

// refreshAllShared skips duplicate background sweeps across multiple apx
// processes when quota.json is still fresh or another process holds quota.lock.
func (f *Fetcher) refreshAllShared(ctx context.Context, freshTTL time.Duration) Report {
	if updatedAt, ok := f.loadSharedCache(); ok && !updatedAt.IsZero() && time.Since(updatedAt) < freshTTL {
		return f.Report()
	}
	release, ok := f.tryAcquireSweepLock()
	if !ok {
		f.loadSharedCache()
		return f.Report()
	}
	defer release()
	// Re-check after acquiring the lock in case the previous holder just wrote fresh data.
	if updatedAt, ok := f.loadSharedCache(); ok && !updatedAt.IsZero() && time.Since(updatedAt) < freshTTL {
		return f.Report()
	}
	return f.RefreshAll(ctx)
}
