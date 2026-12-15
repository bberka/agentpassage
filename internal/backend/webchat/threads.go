package webchat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/filelock"
)

// ThreadRecord persists the link between an apx conversation/thread ID and its
// remote browser chat tab so conversations survive tab closes and browser restarts.
type ThreadRecord struct {
	ThreadID     string    `json:"thread_id"`
	AccountID    string    `json:"account_id"`
	Site         string    `json:"site"`
	Model        string    `json:"model"`
	RemoteURL    string    `json:"remote_url,omitempty"`
	TabID        int       `json:"tab_id,omitempty"`
	Title        string    `json:"title,omitempty"`
	LastMsgCount int       `json:"last_msg_count"`
	EstChars     int       `json:"est_chars"`
	Compactions  int       `json:"compactions,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type threadStoreFile struct {
	Threads map[string]ThreadRecord `json:"threads"`
}

// ThreadStore persists thread-to-tab mappings in <dataDir>/webchat_threads.json.
type ThreadStore struct {
	mu   sync.Mutex
	path string
	mem  map[string]ThreadRecord
}

func NewThreadStore(dataDir string) *ThreadStore {
	var p string
	if dataDir != "" {
		p = filepath.Join(dataDir, "webchat_threads.json")
	}
	return &ThreadStore{
		path: p,
		mem:  make(map[string]ThreadRecord),
	}
}

func threadKey(accountID, threadID string) string {
	return accountID + "|" + threadID
}

func (s *ThreadStore) Get(accountID, threadID string) (ThreadRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		_ = s.loadLocked()
	}
	rec, ok := s.mem[threadKey(accountID, threadID)]
	return rec, ok
}

func (s *ThreadStore) Upsert(rec ThreadRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		_ = s.loadLocked()
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = time.Now().UTC()
	}
	s.mem[threadKey(rec.AccountID, rec.ThreadID)] = rec
	if s.path == "" {
		return nil
	}
	return s.saveLocked()
}

func (s *ThreadStore) Delete(accountID, threadID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		_ = s.loadLocked()
	}
	delete(s.mem, threadKey(accountID, threadID))
	if s.path == "" {
		return nil
	}
	return s.saveLocked()
}

func (s *ThreadStore) List() []ThreadRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		_ = s.loadLocked()
	}
	out := make([]ThreadRecord, 0, len(s.mem))
	for _, rec := range s.mem {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func (s *ThreadStore) loadLocked() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var f threadStoreFile
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	if f.Threads != nil {
		s.mem = f.Threads
	}
	return nil
}

func (s *ThreadStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	release, err := filelock.Acquire(s.path+".lock", 5*time.Second)
	if err != nil {
		return err
	}
	defer release()

	raw, err := json.MarshalIndent(threadStoreFile{Threads: s.mem}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
