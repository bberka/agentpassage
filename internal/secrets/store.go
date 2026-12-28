package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/bberka/agentpassage/internal/filelock"
)

const (
	keyringService       = "agentpassage"
	legacyKeyringService = "acpx"
	maxSecretsBackups    = 5
	secretsLockWait      = 10 * time.Second
)

// Store stores API keys in the OS keychain when available, falling back to a 0600 file.
type Store struct {
	mu           sync.RWMutex
	filePath     string
	useKeyring   bool
	fallbackNote string
	cache        map[string]string
}

func New(dataDir string) *Store {
	s := &Store{
		filePath: filepath.Join(dataDir, "secrets.json"),
		cache:    make(map[string]string),
	}
	// Probe keyring with a non-destructive read.
	if os.Getenv("APX_NO_KEYRING") == "" && os.Getenv("ACPX_NO_KEYRING") == "" {
		_, err := keyring.Get(keyringService, "__apx_probe__")
		if err == nil || errors.Is(err, keyring.ErrNotFound) {
			s.useKeyring = true
		} else {
			s.fallbackNote = err.Error()
		}
	} else {
		s.fallbackNote = "disabled via APX_NO_KEYRING"
	}
	// Load any existing file secrets so keys written before/during fallback remain readable.
	_ = s.loadFileLocked()
	return s
}

// NewFileOnly creates a file-backed secret store (useful for tests or headless setups).
func NewFileOnly(dataDir string) *Store {
	s := &Store{
		filePath:     filepath.Join(dataDir, "secrets.json"),
		useKeyring:   false,
		fallbackNote: "file-only mode",
		cache:        make(map[string]string),
	}
	_ = s.loadFileLocked()
	return s
}

func (s *Store) UsingFileFallback() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.useKeyring
}

func (s *Store) Backend() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.useKeyring {
		return "OS keychain"
	}
	return "file (0600)"
}

func (s *Store) FallbackReason() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.fallbackNote
}

func (s *Store) Set(accountID, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if accountID == "" {
		return fmt.Errorf("empty account id")
	}
	s.cache[accountID] = secret
	if s.useKeyring {
		err := keyring.Set(keyringService, accountID, secret)
		if err == nil {
			// An older file entry would win over the keychain on the next start.
			return s.updateFileLocked(accountID, "")
		}
		s.useKeyring = false
		s.fallbackNote = err.Error()
	}
	return s.updateFileLocked(accountID, secret)
}

func (s *Store) Get(accountID string) (string, error) {
	s.mu.RLock()
	if v, ok := s.cache[accountID]; ok && v != "" {
		s.mu.RUnlock()
		return v, nil
	}
	useKR := s.useKeyring
	s.mu.RUnlock()

	if useKR {
		v, err := keyring.Get(keyringService, accountID)
		if err == nil {
			s.mu.Lock()
			s.cache[accountID] = v
			s.mu.Unlock()
			return v, nil
		}
		if errors.Is(err, keyring.ErrNotFound) {
			// Seamless fallback to legacy "acpx" keychain entries.
			if lv, lerr := keyring.Get(legacyKeyringService, accountID); lerr == nil && lv != "" {
				_ = keyring.Set(keyringService, accountID, lv)
				s.mu.Lock()
				s.cache[accountID] = lv
				s.mu.Unlock()
				return lv, nil
			}
		} else {
			s.mu.Lock()
			s.useKeyring = false
			s.fallbackNote = err.Error()
			s.mu.Unlock()
		}
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.cache[accountID]; ok {
		return v, nil
	}
	return "", os.ErrNotExist
}

func (s *Store) Delete(accountID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, accountID)
	if s.useKeyring {
		_ = keyring.Delete(keyringService, accountID)
	}
	return s.updateFileLocked(accountID, "")
}

// KnownSecrets returns all cached non-empty secrets for log redaction.
func (s *Store) KnownSecrets() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.cache))
	for _, v := range s.cache {
		if len(v) >= 6 {
			out = append(out, v)
		}
	}
	return out
}

// Reload clears the in-memory secret cache and reloads file-backed secrets so a running
// daemon picks up API keys added or updated by another CLI/TUI process.
func (s *Store) Reload() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache = make(map[string]string)
	_ = s.loadFileLocked()
}

func parseSecretsBytes(data []byte) (map[string]string, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("secrets.json is empty")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("secrets.json contains NULL bytes")
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = make(map[string]string)
	}
	return m, nil
}

func (s *Store) loadFileLocked() error {
	data, err := os.ReadFile(s.filePath)
	if err == nil {
		if m, parseErr := parseSecretsBytes(data); parseErr == nil {
			maps.Copy(s.cache, m)
			return nil
		} else {
			err = parseErr
		}
	}
	if m, ok := s.recoverFile(); ok {
		maps.Copy(s.cache, m)
		return nil
	}
	return err
}

func (s *Store) lockSecretsFile() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(s.filePath), 0o700); err != nil {
		return nil, err
	}
	unlock, err := filelock.Acquire(s.filePath+".lock", secretsLockWait)
	if errors.Is(err, filelock.ErrBusy) {
		return nil, errors.New("another apx process is holding the secrets lock")
	}
	return unlock, err
}

func (s *Store) recoverFile() (map[string]string, bool) {
	unlock, err := s.lockSecretsFile()
	if err != nil {
		return nil, false
	}
	defer unlock()

	// Re-check file state after acquiring the lock so we don't overwrite a
	// file that another process just wrote or restored.
	var origErr error
	if data, err := os.ReadFile(s.filePath); err == nil {
		if m, parseErr := parseSecretsBytes(data); parseErr == nil {
			return m, true
		} else {
			origErr = parseErr
		}
	} else {
		origErr = err
	}
	return s.recoverFileLocked(origErr)
}

func (s *Store) recoverFileLocked(origErr error) (map[string]string, bool) {
	for _, bak := range secretsBackupPaths(s.filePath, maxSecretsBackups) {
		data, err := os.ReadFile(bak)
		if err != nil {
			continue
		}
		m, err := parseSecretsBytes(data)
		if err != nil {
			continue
		}
		corruptCopy := ""
		if _, statErr := os.Stat(s.filePath); statErr == nil {
			corruptCopy = fmt.Sprintf("%s.corrupt-%s", s.filePath, time.Now().Format("20060102-150405"))
			if err := os.Rename(s.filePath, corruptCopy); err != nil {
				corruptCopy = ""
			}
		}
		if err := writeSecretsAtomic(s.filePath, data); err != nil {
			return nil, false
		}
		if corruptCopy != "" {
			fmt.Fprintf(os.Stderr, "apx: secrets.json was corrupted (%v); restored from %s (broken copy saved to %s)\n", origErr, filepath.Base(bak), corruptCopy)
		} else {
			fmt.Fprintf(os.Stderr, "apx: secrets.json was missing (%v); restored from %s\n", origErr, filepath.Base(bak))
		}
		return m, true
	}
	return nil, false
}

// updateFileLocked writes one entry of the secrets file, or removes it when
// secret is empty. Other entries stay as they are on disk, so keys read from
// the keychain never reach the file.
func (s *Store) updateFileLocked(accountID, secret string) error {
	unlock, err := s.lockSecretsFile()
	if err != nil {
		return err
	}
	defer unlock()

	m := make(map[string]string)
	data, err := os.ReadFile(s.filePath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if recovered, ok := s.recoverFileLocked(err); ok {
			m = recovered
		}
	case err != nil:
		return err
	default:
		parsed, parseErr := parseSecretsBytes(data)
		if parseErr != nil {
			if recovered, ok := s.recoverFileLocked(parseErr); ok {
				m = recovered
			} else {
				return fmt.Errorf("read %s: %w", s.filePath, parseErr)
			}
		} else {
			m = parsed
		}
	}
	if secret != "" {
		m[accountID] = secret
	} else if _, ok := m[accountID]; !ok {
		return nil
	} else {
		delete(m, accountID)
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	rotateSecretsBackup(s.filePath)
	return writeSecretsAtomic(s.filePath, out)
}

func secretsBackupPaths(path string, count int) []string {
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		if i == 0 {
			out = append(out, path+".bak")
		} else {
			out = append(out, fmt.Sprintf("%s.bak.%d", path, i))
		}
	}
	return out
}

func rotateSecretsBackup(path string) {
	prev, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if _, err := parseSecretsBytes(prev); err != nil {
		return
	}
	slots := secretsBackupPaths(path, maxSecretsBackups)
	if curBak, err := os.ReadFile(slots[0]); err == nil && bytes.Equal(curBak, prev) {
		return
	}
	for i := len(slots) - 1; i >= 1; i-- {
		if _, err := os.Stat(slots[i-1]); err == nil {
			_ = os.Rename(slots[i-1], slots[i])
		}
	}
	_ = writeSecretsAtomic(slots[0], prev)
}

func writeSecretsAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Mask returns a redacted version of a secret suitable for display in TUI/CLI.
func Mask(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return "(none)"
	}
	if len(secret) <= 8 {
		return "••••••••"
	}
	return secret[:4] + "••••" + secret[len(secret)-4:]
}
