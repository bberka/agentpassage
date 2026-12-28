package logbuf

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxFileBytes caps apx.log before it is rotated to apx.log.1.
	DefaultMaxFileBytes int64 = 10 << 20 // 10 MiB
	// DefaultMaxBackups is the number of rotated apx.log.N files kept on disk.
	DefaultMaxBackups = 3
)

type Level string

const (
	LevelInfo  Level = "INFO"
	LevelWarn  Level = "WARN"
	LevelError Level = "ERROR"
)

type Entry struct {
	Time          time.Time `json:"time"`
	Level         Level     `json:"level"`
	Kind          string    `json:"kind"` // "request", "acp", "health", "system"
	Method        string    `json:"method,omitempty"`
	Path          string    `json:"path,omitempty"`
	Model         string    `json:"model,omitempty"`
	UpstreamModel string    `json:"upstream_model,omitempty"`
	Effort        string    `json:"effort,omitempty"`
	Project       string    `json:"project,omitempty"`
	Account       string    `json:"account,omitempty"`
	FailoverHops  int       `json:"failover_hops,omitempty"`
	Status        int       `json:"status,omitempty"`
	DurationMs    int64     `json:"duration_ms,omitempty"`
	TokensIn      int       `json:"tokens_in,omitempty"`
	TokensOut     int       `json:"tokens_out,omitempty"`
	Message       string    `json:"message,omitempty"`
	Error         string    `json:"error,omitempty"`
}

var (
	tokenPattern = regexp.MustCompile(`(?i)(bearer\s+|x-api-key[:=]\s*|sk-[a-zA-Z0-9_-]{8,}|(?:apx|acpx)_[a-fA-F0-9]{8,}|AIza[0-9A-Za-z_-]{16,})([^\s"']*)`)
)

// Buffer keeps recent log entries in memory, redacts secrets, optionally appends to disk, and notifies subscribers.
type Buffer struct {
	mu           sync.RWMutex
	entries      []Entry
	head         int
	count        int
	maxEntries   int
	secretSource func() []string
	extraSecrets []string
	logPath      string
	file         *os.File
	fileSize     int64
	nextRotateAt int64
	maxFileBytes int64
	maxBackups   int
	subs         map[int]chan Entry
	nextSubID    int
}

func New(maxEntries int, dataDir string, secretSource func() []string) *Buffer {
	return NewWithRotation(maxEntries, dataDir, secretSource, DefaultMaxFileBytes, DefaultMaxBackups)
}

func NewWithRotation(maxEntries int, dataDir string, secretSource func() []string, maxFileBytes int64, maxBackups int) *Buffer {
	if maxEntries <= 0 {
		maxEntries = 1000
	}
	if maxBackups < 0 {
		maxBackups = 0
	}
	b := &Buffer{
		entries:      make([]Entry, maxEntries),
		maxEntries:   maxEntries,
		secretSource: secretSource,
		maxFileBytes: maxFileBytes,
		maxBackups:   maxBackups,
		subs:         make(map[int]chan Entry),
	}
	if dataDir != "" {
		logDir := filepath.Join(dataDir, "logs")
		if err := os.MkdirAll(logDir, 0o700); err == nil {
			b.logPath = filepath.Join(logDir, "apx.log")
			b.openOrRotateStartup()
		}
	}
	return b
}

func (b *Buffer) openOrRotateStartup() {
	if b.maxFileBytes > 0 {
		if info, err := os.Stat(b.logPath); err == nil && info.Size() >= b.maxFileBytes {
			b.rotateFiles()
		}
	}
	b.openLogFileLocked()
}

func (b *Buffer) openLogFileLocked() {
	f, err := os.OpenFile(b.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	b.file = f
	if info, err := f.Stat(); err == nil {
		b.fileSize = info.Size()
	} else {
		b.fileSize = 0
	}
}

func (b *Buffer) rotateLocked() {
	if b.file != nil {
		_ = b.file.Close()
		b.file = nil
	}
	rotated := b.rotateFiles()
	b.openLogFileLocked()
	if rotated {
		b.nextRotateAt = b.maxFileBytes
	} else {
		// Retry rotation after another 1 MiB instead of failing os.Rename on
		// every single log line while another process holds apx.log open.
		b.nextRotateAt = b.fileSize + (1 << 20)
	}
}

func (b *Buffer) rotateFiles() bool {
	if b.logPath == "" {
		return false
	}
	if b.maxBackups > 0 {
		_ = os.Remove(fmt.Sprintf("%s.%d", b.logPath, b.maxBackups))
		for i := b.maxBackups - 1; i >= 1; i-- {
			_ = os.Rename(fmt.Sprintf("%s.%d", b.logPath, i), fmt.Sprintf("%s.%d", b.logPath, i+1))
		}
		if err := os.Rename(b.logPath, b.logPath+".1"); err == nil {
			return true
		}
		// Do not truncate on rename failure (e.g. Windows sharing violation):
		// that silently destroys unread logs across processes.
		return false
	}
	_ = os.Truncate(b.logPath, 0)
	return true
}

func (b *Buffer) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.file != nil {
		err := b.file.Close()
		b.file = nil
		return err
	}
	return nil
}

func (b *Buffer) RegisterSecret(s string) {
	if len(s) < 6 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.Contains(b.extraSecrets, s) {
		return
	}
	b.extraSecrets = append(b.extraSecrets, s)
}

func (b *Buffer) snapshotSecrets() []string {
	var out []string
	if b.secretSource != nil {
		out = append(out, b.secretSource()...)
	}
	b.mu.RLock()
	if len(b.extraSecrets) > 0 {
		out = append(out, b.extraSecrets...)
	}
	b.mu.RUnlock()
	return out
}

func redactWithSecrets(s string, secrets []string) string {
	if s == "" {
		return ""
	}
	out := s
	for _, sec := range secrets {
		if len(sec) >= 6 {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	out = tokenPattern.ReplaceAllStringFunc(out, func(m string) string {
		lower := strings.ToLower(m)
		if strings.HasPrefix(lower, "bearer ") {
			return "Bearer [REDACTED]"
		}
		if strings.HasPrefix(lower, "x-api-key") {
			return "x-api-key: [REDACTED]"
		}
		return "[REDACTED]"
	})
	return out
}

func (b *Buffer) Redact(s string) string {
	if s == "" {
		return ""
	}
	return redactWithSecrets(s, b.snapshotSecrets())
}

func (b *Buffer) Add(e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Level == "" {
		e.Level = LevelInfo
	}
	if e.Message != "" || e.Error != "" || e.Path != "" {
		secrets := b.snapshotSecrets()
		e.Message = redactWithSecrets(e.Message, secrets)
		e.Error = redactWithSecrets(e.Error, secrets)
		e.Path = redactWithSecrets(e.Path, secrets)
	}

	b.mu.Lock()
	if b.count < b.maxEntries {
		b.entries[(b.head+b.count)%b.maxEntries] = e
		b.count++
	} else {
		b.entries[b.head] = e
		b.head = (b.head + 1) % b.maxEntries
	}
	if b.file != nil {
		if raw, err := json.Marshal(e); err == nil {
			line := append(raw, '\n')
			threshold := b.maxFileBytes
			if b.nextRotateAt > threshold {
				threshold = b.nextRotateAt
			}
			if b.maxFileBytes > 0 && b.fileSize > 0 && b.fileSize+int64(len(line)) > threshold {
				b.rotateLocked()
			}
			if b.file != nil {
				if n, err := b.file.Write(line); err == nil {
					b.fileSize += int64(n)
				}
			}
		}
	}
	// Send while still holding the lock: Unsubscribe closes a channel under the
	// same lock, so a send can never land on a closed channel. The sends never block.
	for _, ch := range b.subs {
		select {
		case ch <- e:
		default:
		}
	}
	b.mu.Unlock()
}

func (b *Buffer) Info(kind, msg string) {
	b.Add(Entry{Level: LevelInfo, Kind: kind, Message: msg})
}

func (b *Buffer) Warn(kind, msg string) {
	b.Add(Entry{Level: LevelWarn, Kind: kind, Message: msg})
}

func (b *Buffer) Error(kind, msg string, err error) {
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	b.Add(Entry{Level: LevelError, Kind: kind, Message: msg, Error: errStr})
}

func (b *Buffer) Entries() []Entry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Entry, b.count)
	if b.count == 0 {
		return out
	}
	first := min(b.count, b.maxEntries-b.head)
	copy(out, b.entries[b.head:b.head+first])
	if first < b.count {
		copy(out[first:], b.entries[:b.count-first])
	}
	return out
}

func (b *Buffer) Subscribe() (int, <-chan Entry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := b.nextSubID
	b.nextSubID++
	ch := make(chan Entry, 64)
	b.subs[id] = ch
	return id, ch
}

func (b *Buffer) Unsubscribe(id int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ch, ok := b.subs[id]; ok {
		delete(b.subs, id)
		close(ch)
	}
}
