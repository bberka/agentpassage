package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bberka/agentpassage/internal/agylogin"
	"github.com/bberka/agentpassage/internal/alerts"
	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/backend/acpbackend"
	"github.com/bberka/agentpassage/internal/backend/clibackend"
	"github.com/bberka/agentpassage/internal/backend/httpbackend"
	"github.com/bberka/agentpassage/internal/backend/webchat"
	"github.com/bberka/agentpassage/internal/cache"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/health"
	"github.com/bberka/agentpassage/internal/limits"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/pool"
	"github.com/bberka/agentpassage/internal/privacy"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/router"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/sharing"
	"github.com/bberka/agentpassage/internal/usage"
	"github.com/bberka/agentpassage/internal/version"
)

const Version = version.Number

// Commit is the source commit of this build, set with -ldflags -X. It is empty
// for plain `go build` and `go run`.
var Commit string

// BuildVersion is Version plus the build's commit when it is known.
func BuildVersion() string {
	if Commit == "" {
		return Version
	}
	return Version + " (" + Commit + ")"
}

// Server is the local OpenAI & Anthropic compatible HTTP gateway.
type Server struct {
	mu      sync.RWMutex
	dataDir string
	cfg     *config.Config
	// base is the last config this process loaded or saved. ReloadConfig merges
	// local edits against it so a full snapshot cannot drop another process's save.
	base      *config.Config
	secrets   *secrets.Store
	registry  *descriptors.Registry
	router    *router.Router
	pool      *pool.Manager
	httpBE    *httpbackend.Client
	acpBE     *acpbackend.Manager
	cliBE     *clibackend.Manager
	webchatBE *webchat.Manager
	backends  map[string]backend.Backend
	logs      *logbuf.Buffer
	usage     *usage.Tracker
	health    *health.Checker
	quota     *quota.Fetcher
	privacy   *privacy.Filter
	limits    *limits.Tracker
	alerts    *alerts.Notifier
	// quotaAlerts tracks which limit windows already sent a low-quota alert.
	quotaAlerts quotaAlertState
	// balanceAlerts tracks which accounts have an open low-balance alert.
	balanceAlerts balanceAlertState
	cache         *cache.Store
	// now is the clock for client key spend caps and periodic probes; tests replace it.
	now func() time.Time
	// authLimiter blocks IPs that repeat bad API keys.
	authLimiter *authLimiter
	// lastEffortProbe tracks when each ACP account last completed an effort probe (guarded by s.mu).
	lastEffortProbe map[string]time.Time
	// cascadeExhaustedQuota clamps shorter quota windows to 0% left when an enclosing longer window is exhausted (guarded by s.mu).
	cascadeExhaustedQuota bool

	mcpHandler   http.Handler
	mcpProbeAt   time.Time
	mcpProbeAddr string
	mcpProbeKey  string
	mcpProbeOK   bool

	srv          *http.Server
	listener     net.Listener
	running      bool
	attached     bool
	listenOn     string
	remoteSnaps  []pool.AccountSnapshot
	remoteBans   []pool.HealthBanner
	remoteLogs   []logbuf.Entry
	remoteUsage  *usage.Summary
	remoteHealth *health.Report
	remoteQuota  *quota.Report
	syncInFlight atomic.Bool
	syncDirty    atomic.Bool

	gcStop context.CancelFunc
	gcWake chan struct{}
	gcWG   sync.WaitGroup
}

func New(dataDir string, cfg *config.Config, sec *secrets.Store, reg *descriptors.Registry, logs *logbuf.Buffer) *Server {
	rtr := router.New(cfg)
	pm := pool.NewManager(cfg.Accounts)
	pm.SetLoginCheck(func(a []config.AccountConfig) map[string]string { return agylogin.Problems(dataDir, a) })
	acpMgr := acpbackend.NewManager(dataDir, reg, logs, cfg.ACP.ToolActivity)
	cliMgr := clibackend.NewManager(dataDir, reg, logs)
	webchatMgr := webchat.NewManager(dataDir, logs)
	webchatMgr.SetConfig(cfg.WebChat, cfg.Sessions)
	webchatMgr.SetDaemonTarget(webchatDaemonURL(cfg), cfg.Server.LocalKey)
	s := &Server{
		dataDir:         dataDir,
		cfg:             cfg,
		base:            config.Clone(cfg),
		secrets:         sec,
		registry:        reg,
		router:          rtr,
		pool:            pm,
		httpBE:          httpbackend.New(),
		acpBE:           acpMgr,
		cliBE:           cliMgr,
		webchatBE:       webchatMgr,
		logs:            logs,
		now:             time.Now,
		authLimiter:     newAuthLimiter(time.Now),
		lastEffortProbe: make(map[string]time.Time),
		alerts:          alerts.New(cfg.Alerts),
		cache:           cache.New(cfg.Cache.MaxEntries, time.Duration(cfg.Cache.TTLSeconds)*time.Second),
	}
	s.usage = usage.NewWithClock(dataDir, func() time.Time { return s.now() })
	webchatMgr.SetTokenCheck(func(tok string) bool {
		s.mu.RLock()
		c := s.cfg
		s.mu.RUnlock()
		if c == nil || c.Server.LocalKey == "" {
			return true
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(c.Server.LocalKey)) == 1 {
			return true
		}
		for _, k := range c.Server.APIKeys {
			if !k.Disabled && k.EffectiveRole() == config.KeyRoleAdmin &&
				subtle.ConstantTimeCompare([]byte(tok), []byte(k.Key)) == 1 {
				return true
			}
		}
		return false
	})
	s.backends = map[string]backend.Backend{
		config.KindACP:     acpMgr,
		config.KindCLI:     cliMgr,
		config.KindWebChat: webchatMgr,
		config.KindAPIKey: s.httpBE.AsBackend(func(accountID string) string {
			if s.secrets == nil {
				return ""
			}
			k, _ := s.secrets.Get(accountID)
			return k
		}),
	}
	acpMgr.SetBuiltInMCP(s.BuiltInMCPTarget)
	cliMgr.SetBuiltInMCP(s.BuiltInMCPTarget)
	// Records the tools an existing setup already shares, once.
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := sharing.Open(dataDir, home, cfg.Accounts); err != nil && logs != nil {
			logs.Warn("tools", err.Error())
		}
	}
	// Local server starts and stops are shared with other apx processes
	// through files in the data dir.
	if err := s.httpBE.SetStateDir(dataDir); err != nil && logs != nil {
		logs.Warn("system", err.Error())
	}
	s.health = health.New(
		func() []config.AccountConfig {
			s.mu.RLock()
			defer s.mu.RUnlock()
			return append([]config.AccountConfig(nil), s.cfg.Accounts...)
		},
		func(ctx context.Context, acct config.AccountConfig) ([]string, error) {
			var probed bool
			res, err := s.DiscoverAccount(ctx, acct, func(models []string) bool {
				probed = s.shouldProbeACPEfforts(acct, models)
				return probed
			})
			if err == nil {
				if probed && res.EffortsComplete {
					s.recordEffortProbe(acct.ID)
				}
				replaceEfforts := acct.Kind == config.KindACP && res.EffortsComplete
				if len(res.Models) > 0 || len(res.Labels) > 0 || len(res.Efforts) > 0 || len(res.ModelMeta) > 0 || replaceEfforts {
					s.persistAccountMetadata(acct.ID, res.Models, res.Labels, res.Efforts, replaceEfforts, res.ModelMeta)
				}
			}
			return res.Models, err
		},
		func(acct config.AccountConfig, _ []string, err error) {
			if err == nil {
				s.pool.RecordSuccess(acct.ID)
			} else if be, ok := backend.AsBackendError(err); ok {
				if be.Kind == backend.ErrKindAuth || be.Kind == backend.ErrKindRestricted || be.Kind == backend.ErrKindRateLimit {
					s.pool.RecordError(acct.ID, err, config.RoutingRule{Strategy: config.StrategyManual})
				}
			}
		},
		logs,
		cfg.Health,
	)
	s.quota = quota.New(
		dataDir,
		func() []config.AccountConfig {
			s.mu.RLock()
			defer s.mu.RUnlock()
			return append([]config.AccountConfig(nil), s.cfg.Accounts...)
		},
		func() usage.Summary {
			return s.LiveUsage()
		},
		func(accountID string) string {
			if sec == nil {
				return ""
			}
			k, _ := sec.Get(accountID)
			return k
		},
	)
	s.limits = limits.New(dataDir)
	s.quota.SetOnRefresh(func(rep quota.Report) {
		s.checkQuotaAlerts(rep)
		s.observeLimits(rep)
	})
	if logs != nil {
		s.alerts.SetErrorHook(func(err error) { logs.Warn("system", err.Error()) })
	}
	s.httpBE.SetHeaderHook(s.quota.RecordHTTPHeaders)
	if logs != nil {
		s.httpBE.SetServerLog(func(acct config.AccountConfig, message string, err error) {
			e := logbuf.Entry{Level: logbuf.LevelInfo, Kind: "server", Account: acct.Backend + "/" + acct.Name, Message: message}
			if err != nil {
				e.Level, e.Error = logbuf.LevelWarn, err.Error()
			}
			logs.Add(e)
		})
	}
	pm.SetSelectEnricher(s.enrichPoolSelectRequest)
	pm.SetLoginRestoredHook(func(acct config.AccountConfig) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		s.health.CheckOne(ctx, acct)
	})
	pm.SetAutoDisableHook(func(accountID, reason string) {
		// Reload under the file lock. Saving s.cfg here would write a snapshot
		// from before another process's update and drop that update.
		_, _ = config.Update(s.dataDir, func(cfg *config.Config) error {
			for i := range cfg.Accounts {
				if cfg.Accounts[i].ID == accountID {
					cfg.Accounts[i].Enabled = false
					cfg.Accounts[i].DisabledReason = reason
					break
				}
			}
			return nil
		})
		// Swap in a new config. Writing the fields of the published struct races
		// with readers that do not hold s.mu.
		s.mu.Lock()
		next := config.Clone(s.cfg)
		if next != nil {
			for i := range next.Accounts {
				if next.Accounts[i].ID == accountID {
					next.Accounts[i].Enabled = false
					next.Accounts[i].DisabledReason = reason
					break
				}
			}
			s.cfg = next
		}
		s.mu.Unlock()
		if next != nil {
			s.applyRuntimeConfig(next)
		}
		if s.logs != nil {
			s.logs.Warn("health", fmt.Sprintf("account %s auto-disabled: %s", accountID, reason))
		}
		if s.alerts != nil {
			s.alerts.Notify("disable:"+accountID, alerts.Event{
				Kind:     "auth_disabled",
				Severity: "critical",
				Account:  accountID,
				Title:    accountID + " disabled",
				Message:  shortText(reason, 100),
			})
		}
	})
	s.applyRuntimeConfig(cfg)
	return s
}

// shortText cuts s to at most n characters for a notification body.
func shortText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func (s *Server) Config() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Server) Pool() *pool.Manager             { return s.pool }
func (s *Server) Router() *router.Router          { return s.router }
func (s *Server) Secrets() *secrets.Store         { return s.secrets }
func (s *Server) Registry() *descriptors.Registry { return s.registry }
func (s *Server) ACP() *acpbackend.Manager        { return s.acpBE }
func (s *Server) WebChat() *webchat.Manager       { return s.webchatBE }
func (s *Server) CLI() *clibackend.Manager        { return s.cliBE }
func (s *Server) Logs() *logbuf.Buffer            { return s.logs }
func (s *Server) Usage() *usage.Tracker           { return s.usage }
func (s *Server) Health() *health.Checker         { return s.health }
func (s *Server) Quota() *quota.Fetcher           { return s.quota }
func (s *Server) DataDir() string                 { return s.dataDir }

// StopStartCommands stops account start commands that are still running. An
// apx process that serves requests calls it before it exits.
func (s *Server) StopStartCommands() { s.httpBE.Close() }

func (s *Server) ReloadConfig(cfg *config.Config) error {
	if cfg == nil {
		return fmt.Errorf("reload config: nil config")
	}
	s.mu.Lock()
	base := config.Clone(s.base)
	next := config.Clone(cfg)
	prevKey := ""
	if s.cfg != nil {
		prevKey = s.cfg.Server.LocalKey
	}
	attached := s.attached
	addr := s.listenOn
	s.mu.Unlock()

	stored, err := config.UpdateCreated(s.dataDir, func(disk *config.Config, created bool) error {
		if created {
			*disk = *config.Clone(next)
			return nil
		}
		merged := config.Merge(base, next, disk)
		*disk = *merged
		return nil
	})
	if err != nil {
		return err
	}
	s.installConfig(stored)

	// An attached daemon must reload the saved file before returning. Refresh
	// its live telemetry snapshots asynchronously so rapid model/account edits
	// do not block on five HTTP GETs (including the large /admin/usage payload).
	if attached && addr != "" {
		key := prevKey
		if key == "" {
			key = stored.Server.LocalKey
		}
		if err := s.notifyRemoteReload(addr, key); err == nil {
			s.triggerDaemonSync()
		}
	}
	return nil
}

// ApplyLoadedConfig installs a config just read from disk. It does not write
// the file; the watcher uses it so a reload cannot overwrite a newer save.
func (s *Server) ApplyLoadedConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	s.installConfig(cfg)
}

func (s *Server) installConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	// Publish a new pointer. Overwriting *s.cfg in place is a data race: request
	// handlers, the router, the pool and the health checker read fields without
	// holding s.mu, and a struct copy is not one atomic write.
	fresh := config.Clone(cfg)
	s.mu.Lock()
	s.cfg = fresh
	s.base = config.Clone(fresh)
	// An account with no stored efforts is probed again. Both ReloadConfig and
	// ApplyLoadedConfig come through here, including the apx acp bridge watcher.
	for _, a := range fresh.Accounts {
		if len(a.ModelEfforts) == 0 {
			delete(s.lastEffortProbe, a.ID)
		}
	}
	s.mu.Unlock()

	// An account key replaced by another process lives in the secret store.
	// Both ReloadConfig and ApplyLoadedConfig come through here, including the
	// apx acp bridge watcher.
	if s.secrets != nil {
		s.secrets.Reload()
	}
	s.applyRuntimeConfig(fresh)
}

// applyRuntimeConfig propagates runtime settings from cfg to Server fields and
// every subsystem. Used by New, installConfig, and auto-disable so all three
// paths stay in sync.
func (s *Server) applyRuntimeConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	s.mu.Lock()
	s.cascadeExhaustedQuota = cfg.UI.EffectiveCascadeExhaustedQuota()
	s.privacy = privacy.NewFilter(cfg.Privacy)
	s.mu.Unlock()

	if s.logs != nil {
		s.logs.RegisterSecret(cfg.Server.LocalKey)
		for _, k := range cfg.Server.APIKeys {
			s.logs.RegisterSecret(k.Key)
		}
	}
	if s.router != nil {
		s.router.UpdateConfig(cfg)
	}
	if s.pool != nil {
		s.pool.SyncAccounts(cfg.Accounts)
	}
	if s.httpBE != nil {
		s.httpBE.SetIdleAccounts(cfg.Accounts)
		s.httpBE.SetAutoCompact(cfg.Sessions.AutoCompactPercent, cfg.Sessions.AutoCompactTokens)
		s.httpBE.SetAutoCompactIdle(cfg.Sessions.AutoCompactIdle())
	}
	if s.acpBE != nil {
		s.acpBE.SetToolActivity(cfg.ACP.ToolActivity)
		s.acpBE.SetSilenceTimeout(cfg.Server.AgentSilenceTimeout())
		s.acpBE.SetAutoCompact(cfg.Sessions.AutoCompactPercent, cfg.Sessions.AutoCompactTokens)
		s.acpBE.SetAutoCompactIdle(cfg.Sessions.AutoCompactIdle())
	}
	if s.cliBE != nil {
		s.cliBE.SetSilenceTimeout(cfg.Server.AgentSilenceTimeout())
		s.cliBE.SetAutoCompact(cfg.Sessions.AutoCompactPercent, cfg.Sessions.AutoCompactTokens)
		s.cliBE.SetAutoCompactIdle(cfg.Sessions.AutoCompactIdle())
	}
	if s.webchatBE != nil {
		s.webchatBE.SetConfig(cfg.WebChat, cfg.Sessions)
		s.webchatBE.SetDaemonTarget(webchatDaemonURL(cfg), cfg.Server.LocalKey)
	}
	if s.health != nil {
		s.health.UpdateConfig(cfg.Health)
	}
	if s.alerts != nil {
		s.alerts.UpdateConfig(cfg.Alerts)
	}
	s.syncAutoGC(cfg)
}

// NotifyRunningDaemon asks an already-running apx daemon/service to hot-reload config & secrets.
func NotifyRunningDaemon(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	addr := net.JoinHostPort(cfg.Server.Bind, strconv.Itoa(cfg.Server.Port))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/admin/reload", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Server.LocalKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// DetachAndStopLocal stops only the local embedded HTTP listener (used when handing off to an OS background service).
func (s *Server) DetachAndStopLocal(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.running = false
	s.attached = false
	s.mu.Unlock()
	if srv != nil {
		return srv.Shutdown(ctx)
	}
	return nil
}

func (s *Server) notifyRemoteReload(addr, key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/admin/reload", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("remote reload HTTP %d", resp.StatusCode)
	}
	return nil
}

// AttachIfRunning checks if an apx daemon is already listening on the configured host:port.
// If so, switches this Server into attached client mode instead of failing with address-in-use.
func (s *Server) AttachIfRunning() (bool, error) {
	s.mu.RLock()
	addr := net.JoinHostPort(s.cfg.Server.Bind, strconv.Itoa(s.cfg.Server.Port))
	s.mu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return false, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("unexpected healthz status %d", resp.StatusCode)
	}
	var hz struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&hz); err != nil || hz.Status != "ok" || hz.Version == "" {
		return false, fmt.Errorf("listener on %s is not apx", addr)
	}

	s.mu.Lock()
	s.attached = true
	s.running = true
	s.listenOn = addr
	s.mu.Unlock()

	s.SyncFromDaemon()
	return true, nil
}

// Attached reports whether this Server is attached to an already-running apx daemon/service.
func (s *Server) Attached() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.attached
}

// triggerDaemonSync starts a background SyncFromDaemon unless one is already running.
// If another reload arrives mid-sync, it loops once more so snapshots never go stale.
func (s *Server) triggerDaemonSync() {
	s.syncDirty.Store(true)
	if !s.syncInFlight.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for {
			s.syncDirty.Store(false)
			s.SyncFromDaemon()
			if s.syncDirty.Load() {
				continue
			}
			s.syncInFlight.Store(false)
			if s.syncDirty.Load() && s.syncInFlight.CompareAndSwap(false, true) {
				continue
			}
			return
		}
	}()
}

// SyncFromDaemon refreshes live account snapshots, banners, and logs when attached to a background daemon.
func (s *Server) SyncFromDaemon() {
	s.mu.RLock()
	attached := s.attached
	addr := s.listenOn
	key := s.cfg.Server.LocalKey
	s.mu.RUnlock()
	if !attached || addr == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	base := "http://" + addr + "/admin/"
	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		if st, ok := fetchDaemon[struct {
			Accounts []pool.AccountSnapshot `json:"accounts"`
			Banners  []pool.HealthBanner    `json:"banners"`
		}](ctx, base+"state", key); ok {
			s.mu.Lock()
			s.remoteSnaps = st.Accounts
			s.remoteBans = st.Banners
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		if lg, ok := fetchDaemon[struct {
			Entries []logbuf.Entry `json:"entries"`
		}](ctx, base+"logs", key); ok {
			s.mu.Lock()
			s.remoteLogs = lg.Entries
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		if sum, ok := fetchDaemon[usage.Summary](ctx, base+"usage", key); ok {
			s.mu.Lock()
			s.remoteUsage = &sum
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		if rep, ok := fetchDaemon[health.Report](ctx, base+"health", key); ok {
			s.mu.Lock()
			s.remoteHealth = &rep
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		if rep, ok := fetchDaemon[quota.Report](ctx, base+"quota", key); ok {
			s.mu.Lock()
			s.remoteQuota = &rep
			s.mu.Unlock()
		}
	}()
	wg.Wait()
}

// fetchDaemon GETs and decodes a daemon admin endpoint; ok is false on any failure.
func fetchDaemon[T any](ctx context.Context, url, key string) (out T, ok bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return out, false
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, false
	}
	defer resp.Body.Close()
	ok = resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&out) == nil
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return out, ok
}

// postDaemon POSTs to a daemon admin endpoint and decodes the reply.
func postDaemon[T any](ctx context.Context, url, key string) (out T, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("daemon returned HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&out)
	return out, err
}

func (s *Server) applyQuotaCascade(rep quota.Report) quota.Report {
	s.mu.RLock()
	cascade := s.cascadeExhaustedQuota
	s.mu.RUnlock()
	if !cascade {
		return rep
	}
	return quota.CascadeExhausted(rep)
}

// LiveQuota returns the latest subscription quota & rolling usage report.
func (s *Server) LiveQuota() quota.Report {
	s.mu.RLock()
	attached := s.attached
	rq := s.remoteQuota
	s.mu.RUnlock()
	if attached && rq != nil {
		return s.applyQuotaCascade(*rq)
	}
	if s.quota == nil {
		return quota.Report{}
	}
	return s.applyQuotaCascade(s.quota.Report())
}

// RefreshQuotaNow fetches fresh subscription limits (via daemon if attached, or locally).
func (s *Server) RefreshQuotaNow(ctx context.Context, accountID string) (quota.Report, error) {
	s.mu.RLock()
	attached := s.attached
	addr := s.listenOn
	key := s.cfg.Server.LocalKey
	s.mu.RUnlock()

	if attached && addr != "" {
		url := "http://" + addr + "/admin/quota/refresh"
		if accountID != "" {
			url += "?account=" + neturl.QueryEscape(accountID)
		}
		rep, err := postDaemon[quota.Report](ctx, url, key)
		if err != nil {
			return quota.Report{}, err
		}
		s.mu.Lock()
		s.remoteQuota = &rep
		s.mu.Unlock()
		return s.applyQuotaCascade(rep), nil
	}

	if accountID != "" {
		if acct := s.Config().FindAccount(accountID); acct != nil {
			if acct.Enabled {
				s.quota.RefreshOne(ctx, *acct)
			}
			return s.applyQuotaCascade(s.quota.Report()), nil
		}
	}
	return s.applyQuotaCascade(s.quota.RefreshAll(ctx)), nil
}

// LiveHealth returns the latest health check report (from daemon when attached, or local checker).
func (s *Server) LiveHealth() health.Report {
	s.mu.RLock()
	attached := s.attached
	rh := s.remoteHealth
	s.mu.RUnlock()
	if attached && rh != nil {
		return *rh
	}
	if s.health == nil {
		return health.Report{Overall: health.StatusUnknown}
	}
	return s.health.Report()
}

// CheckHealthNow runs an immediate health sweep (on the attached daemon if attached, or locally).
func (s *Server) CheckHealthNow(ctx context.Context, accountID string) (health.Report, error) {
	s.mu.RLock()
	attached := s.attached
	addr := s.listenOn
	key := s.cfg.Server.LocalKey
	s.mu.RUnlock()

	if attached && addr != "" {
		url := "http://" + addr + "/admin/health/check"
		if accountID != "" {
			url += "?account=" + neturl.QueryEscape(accountID)
		}
		rep, err := postDaemon[health.Report](ctx, url, key)
		if err != nil {
			return health.Report{}, err
		}
		s.mu.Lock()
		s.remoteHealth = &rep
		s.mu.Unlock()
		return rep, nil
	}

	if accountID != "" {
		if acct := s.Config().FindAccount(accountID); acct != nil {
			if acct.Enabled {
				s.health.CheckOne(ctx, *acct)
			}
			return s.health.Report(), nil
		}
	}
	return s.health.CheckAll(ctx), nil
}

// LiveUsage returns usage summary from the background daemon when attached, or local tracker.
func (s *Server) LiveUsage() usage.Summary {
	return s.LiveUsagePeriod("all")
}

// LiveUsagePeriod returns a period-filtered usage summary ("1h", "24h", "7d", "30d", "all").
func (s *Server) LiveUsagePeriod(period string) usage.Summary {
	if period == "" {
		period = "all"
	}
	s.mu.RLock()
	attached := s.attached
	ru := s.remoteUsage
	addr := s.listenOn
	key := s.cfg.Server.LocalKey
	s.mu.RUnlock()
	if attached {
		if period != "all" && addr != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if sum, ok := fetchDaemon[usage.Summary](ctx, "http://"+addr+"/admin/usage?period="+period, key); ok {
				return sum
			}
		}
		if ru != nil {
			return *ru
		}
	}
	if s.usage == nil {
		return usage.Summary{}
	}
	return s.usage.SummaryPeriod(period)
}

// UsageHubURL returns the localhost URL for the web Usage Report Hub.
func (s *Server) UsageHubURL(withKey bool) string {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	base := strings.TrimSuffix(cfg.BaseURL(), "/v1") + "/usage"
	if withKey && cfg.Server.LocalKey != "" {
		return base + "?key=" + cfg.Server.LocalKey
	}
	return base
}

// LiveSnapshots returns live account snapshots (from the remote daemon when attached, or local pool).
func (s *Server) LiveSnapshots() []pool.AccountSnapshot {
	s.mu.RLock()
	attached := s.attached
	snaps := s.remoteSnaps
	s.mu.RUnlock()
	if attached && len(snaps) > 0 {
		return snaps
	}
	return s.pool.Snapshots()
}

// LiveBanners returns live health banners (from the remote daemon when attached, or local pool).
func (s *Server) LiveBanners() []pool.HealthBanner {
	s.mu.RLock()
	attached := s.attached
	bans := s.remoteBans
	s.mu.RUnlock()
	if attached {
		return bans
	}
	return s.pool.Banners()
}

// LiveLogEntries returns recent log entries (from the remote daemon when attached, or local buffer).
func (s *Server) LiveLogEntries() []logbuf.Entry {
	s.mu.RLock()
	attached := s.attached
	logs := s.remoteLogs
	s.mu.RUnlock()
	if attached && len(logs) > 0 {
		return logs
	}
	if s.logs == nil {
		return nil
	}
	return s.logs.Entries()
}

func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listenOn != "" {
		return s.listenOn
	}
	return fmt.Sprintf("%s:%d", s.cfg.Server.Bind, s.cfg.Server.Port)
}

func (s *Server) Running() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /usage", s.handleUsageHub)
	mux.HandleFunc("GET /favicon.svg", s.handleFaviconSVG)
	mux.HandleFunc("GET /favicon.ico", s.handleFaviconICO)
	mux.HandleFunc("GET /admin/state", s.withDashboardReadAuth(s.handleAdminState))
	mux.HandleFunc("GET /admin/logs", s.withAdminAuth(s.handleAdminLogs))
	mux.HandleFunc("GET /admin/usage", s.withDashboardReadAuth(s.handleAdminUsage))
	mux.HandleFunc("GET /admin/quota", s.withDashboardReadAuth(s.handleAdminQuota))
	mux.HandleFunc("GET /admin/route/explain", s.withAdminAuth(s.handleAdminRouteExplain))
	mux.HandleFunc("POST /admin/quota/refresh", s.withAdminAuth(s.handleAdminQuotaRefresh))
	mux.HandleFunc("GET /admin/health", s.withDashboardReadAuth(s.handleAdminHealth))
	mux.HandleFunc("POST /admin/health/check", s.withAdminAuth(s.handleAdminHealthCheck))
	mux.HandleFunc("GET /admin/webchat/status", s.withAdminAuth(s.handleAdminWebChatStatus))
	mux.HandleFunc("GET /_apx/webchat/ws", s.webchatBE.ServeWS)
	mux.HandleFunc("GET /_apx/webchat/models", s.webchatBE.ServeProxyModels)
	mux.HandleFunc("POST /_apx/webchat/turn", s.webchatBE.ServeProxyTurn)
	mux.HandleFunc("POST /admin/reload", s.withAdminAuth(s.handleAdminReload))
	mux.HandleFunc("POST /admin/export", s.withAdminAuth(s.handleAdminExport))
	mux.HandleFunc("POST /admin/bundle", s.withAdminAuth(s.handleAdminBundle))
	mux.HandleFunc("GET /v1/models", s.withAuth(s.handleListModels))
	mux.HandleFunc("POST /v1/chat/completions", s.withAuth(s.withKeyBudget(s.handleChatCompletions)))
	mux.HandleFunc("POST /v1/responses", s.withAuth(s.withKeyBudget(s.handleOpenAIResponses)))
	mux.HandleFunc("POST /v1/messages", s.withAuth(s.withKeyBudget(s.handleAnthropicMessages)))
	mux.HandleFunc("POST /v1/embeddings", s.withAuth(s.withKeyBudget(s.handleEmbeddings)))
	mux.HandleFunc("POST /v1/rerank", s.withAuth(s.withKeyBudget(s.handleRerank)))
	mux.HandleFunc("POST /v1/images/generations", s.withAuth(s.withKeyBudget(s.handleOpenAIImages)))
	mux.HandleFunc("POST /v1/audio/speech", s.withAuth(s.withKeyBudget(s.handleOpenAIAudioSpeech)))
	mux.HandleFunc("POST /v1/audio/transcriptions", s.withAuth(s.withKeyBudget(s.handleOpenAIAudioTranscriptions)))
	mux.HandleFunc("POST /mcp", s.withAuth(s.handleMCP))
	mux.HandleFunc("GET /mcp", s.withAuth(s.handleMCP))
	mux.HandleFunc("DELETE /mcp", s.withAuth(s.handleMCP))
	s.registerCLIProxyCompatRoutes(mux)
	return withBarePaths(withCORS(mux))
}

// SetMCPHandler installs the HTTP handler for apx's built-in /mcp endpoint.
func (s *Server) SetMCPHandler(h http.Handler) {
	s.mu.Lock()
	s.mcpHandler = h
	s.mu.Unlock()
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	h := s.mcpHandler
	s.mu.RUnlock()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

// BuiltInMCPTarget returns the local HTTP /mcp URL and bearer token when this
// gateway or a matching local apx daemon is serving /mcp. It returns ("", "")
// when no HTTP /mcp endpoint is reachable so callers fall back to `apx mcp`.
func (s *Server) BuiltInMCPTarget() (string, string) {
	s.mu.RLock()
	running := s.running
	hasHandler := s.mcpHandler != nil
	listenOn := s.listenOn
	bind := ""
	port := 0
	key := ""
	if s.cfg != nil {
		bind = s.cfg.Server.Bind
		port = s.cfg.Server.Port
		key = s.cfg.Server.LocalKey
	}
	probeAt := s.mcpProbeAt
	probeAddr := s.mcpProbeAddr
	probeKey := s.mcpProbeKey
	probeOK := s.mcpProbeOK
	s.mu.RUnlock()

	if key == "" {
		return "", ""
	}
	addr := loopbackHostPort(listenOn, bind, port)
	if addr == "" {
		return "", ""
	}
	targetURL := "http://" + addr + "/mcp"
	if running && hasHandler {
		return targetURL, key
	}

	now := s.now()
	if probeAddr == addr && probeKey == key && now.Sub(probeAt) < 30*time.Second {
		if probeOK {
			return targetURL, key
		}
		return "", ""
	}

	ok := probeLocalMCP(targetURL, key)
	s.mu.Lock()
	s.mcpProbeAt = now
	s.mcpProbeAddr = addr
	s.mcpProbeKey = key
	s.mcpProbeOK = ok
	s.mu.Unlock()
	if ok {
		return targetURL, key
	}
	return "", ""
}

func loopbackHostPort(listenOn, bind string, port int) string {
	host, portStr := bind, ""
	if listenOn != "" {
		if h, p, err := net.SplitHostPort(listenOn); err == nil {
			host, portStr = h, p
		}
	}
	if portStr == "" {
		if port <= 0 {
			return ""
		}
		portStr = strconv.Itoa(port)
	}
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, portStr)
}

func probeLocalMCP(targetURL, bearer string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

func (s *Server) Start() error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	cfg := s.cfg
	if !cfg.IsLoopbackBind() && !cfg.Server.AllowRemote {
		s.mu.Unlock()
		return fmt.Errorf("refusing to bind to non-loopback address %q without --allow-remote", cfg.Server.Bind)
	}
	addr := net.JoinHostPort(cfg.Server.Bind, strconv.Itoa(cfg.Server.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	s.listener = ln
	s.srv = srv
	s.running = true
	s.listenOn = ln.Addr().String()
	s.mu.Unlock()
	if s.webchatBE != nil {
		s.webchatBE.SetLocalServer(true)
	}

	if !cfg.IsLoopbackBind() && s.logs != nil {
		s.logs.Warn("system", fmt.Sprintf("WARNING: gateway bound to non-loopback address %s", ln.Addr().String()))
	} else if s.logs != nil {
		s.logs.Info("system", fmt.Sprintf("gateway listening on http://%s/v1", ln.Addr().String()))
	}

	if s.health != nil {
		s.health.Start()
	}
	if s.quota != nil {
		s.quota.Start()
	}
	s.startAutoGCIfEnabled()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			if s.logs != nil {
				s.logs.Error("system", "http server error", err)
			}
		}
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.running = false
	s.mu.Unlock()
	s.acpBE.Close()
	s.cliBE.Close()
	s.httpBE.Close()
	if s.health != nil {
		s.health.Stop()
	}
	if s.quota != nil {
		s.quota.Stop()
	}
	s.stopAutoGC()
	if s.usage != nil {
		_ = s.usage.Close()
	}
	if srv != nil {
		return srv.Shutdown(ctx)
	}
	return nil
}

// TestAccount runs a live connectivity test against an API-key, ACP, or direct CLI account and returns discovered models.
func (s *Server) TestAccount(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	models, _, err := s.TestAccountWithLabels(ctx, acct)
	return models, err
}

// TestAccountWithLabels runs a live connectivity test and also returns upstream display names
// (e.g. "fable" -> "Fable 5.2") when the backend provides them.
func (s *Server) TestAccountWithLabels(ctx context.Context, acct config.AccountConfig) ([]string, map[string]string, error) {
	models, labels, _, err := s.TestAccountDiscovery(ctx, acct)
	return models, labels, err
}

const effortProbeInterval = 24 * time.Hour

// TestAccountDiscovery runs a live connectivity test and returns discovered model IDs,
// upstream display names, and ACP-discovered thought_level/effort options.
func (s *Server) TestAccountDiscovery(ctx context.Context, acct config.AccountConfig) ([]string, map[string]string, map[string][]string, error) {
	res, err := s.DiscoverAccount(ctx, acct, nil)
	return res.Models, res.Labels, res.Efforts, err
}

func (s *Server) backendFor(kind string) backend.Backend {
	if be, ok := s.backends[kind]; ok {
		return be
	}
	return s.backends[config.KindAPIKey]
}

// DiscoverAccount runs a live connectivity test and returns discovered model IDs,
// upstream display names, and ACP-discovered thought_level/effort options.
// When shouldProbe is nil, ACP accounts always probe all models; otherwise
// shouldProbe decides whether to run per-model effort switches.
func (s *Server) DiscoverAccount(ctx context.Context, acct config.AccountConfig, shouldProbe func(models []string) bool) (backend.DiscoveryResult, error) {
	res, err := s.backendFor(acct.Kind).Discover(ctx, acct, backend.DiscoverOptions{ShouldProbe: shouldProbe})
	if err == nil && shouldProbe == nil && res.EffortsComplete {
		s.recordEffortProbe(acct.ID)
	}
	return res, err
}

func (s *Server) shouldProbeACPEfforts(acct config.AccountConfig, discoveredModels []string) bool {
	s.mu.RLock()
	cur := acct
	if found := s.cfg.FindAccount(acct.ID); found != nil {
		cur = *found
	}
	last := s.lastEffortProbe[acct.ID]
	now := s.now()
	s.mu.RUnlock()

	stored := cur.AvailableModels
	if len(stored) == 0 {
		stored = cur.Models
	}
	if !sameModelSet(stored, discoveredModels) {
		return true
	}
	if len(cur.ModelEfforts) == 0 && last.IsZero() {
		return true
	}
	return last.IsZero() || now.Sub(last) >= effortProbeInterval
}

func (s *Server) recordEffortProbe(accountID string) {
	s.mu.Lock()
	s.lastEffortProbe[accountID] = s.now()
	s.mu.Unlock()
}

func sameModelSet(a, b []string) bool {
	setA := make(map[string]struct{}, len(a))
	for _, m := range a {
		if m = strings.TrimSpace(m); m != "" {
			setA[m] = struct{}{}
		}
	}
	setB := make(map[string]struct{}, len(b))
	for _, m := range b {
		if m = strings.TrimSpace(m); m != "" {
			setB[m] = struct{}{}
		}
	}
	if len(setA) != len(setB) {
		return false
	}
	for m := range setA {
		if _, ok := setB[m]; !ok {
			return false
		}
	}
	return true
}

func (s *Server) persistAccountMetadata(accountID string, models []string, labels map[string]string, efforts map[string][]string, replaceEfforts bool, meta map[string]config.ModelMeta) {
	s.mu.Lock()
	idx := -1
	for i := range s.cfg.Accounts {
		if s.cfg.Accounts[i].ID == accountID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return
	}

	acct := s.cfg.Accounts[idx]
	acct.Models = append([]string(nil), acct.Models...)
	acct.AvailableModels = append([]string(nil), acct.AvailableModels...)
	acct.DisabledModels = append([]string(nil), acct.DisabledModels...)
	if acct.ModelMeta != nil {
		cp := make(map[string]config.ModelMeta, len(acct.ModelMeta))
		maps.Copy(cp, acct.ModelMeta)
		acct.ModelMeta = cp
	}
	if acct.ModelLabels != nil {
		cp := make(map[string]string, len(acct.ModelLabels))
		maps.Copy(cp, acct.ModelLabels)
		acct.ModelLabels = cp
	}
	if acct.ModelEfforts != nil {
		cp := make(map[string][]string, len(acct.ModelEfforts))
		for k, v := range acct.ModelEfforts {
			cp[k] = append([]string(nil), v...)
		}
		acct.ModelEfforts = cp
	}

	changed := false
	if len(models) > 0 {
		prevAvail := strings.Join(acct.AvailableModels, "\x00")
		prevModels := strings.Join(acct.Models, "\x00")
		acct.MergeDiscoveredModels(models, s.cfg.Accounts...)
		if strings.Join(acct.AvailableModels, "\x00") != prevAvail ||
			strings.Join(acct.Models, "\x00") != prevModels {
			changed = true
		}
	}
	if acct.MergeModelMeta(meta) {
		changed = true
	}
	if acct.MergeModelLabels(labels) {
		changed = true
	}
	if replaceEfforts {
		if acct.ReplaceModelEfforts(efforts) {
			changed = true
		}
	} else if acct.MergeModelEfforts(efforts) {
		changed = true
	}
	if !changed {
		s.mu.Unlock()
		return
	}

	// Clone before mutating so readers holding the previous *config.Config
	// pointer without s.mu do not race with this update.
	cfg := config.Clone(s.cfg)
	cfg.Accounts[idx] = acct
	s.cfg = cfg
	// Copy while the lock is held. Health checks for two accounts run at once,
	// and each one saves; reading s.cfg again after this lock would race.
	snap := config.Clone(cfg)
	s.base = config.Clone(cfg)
	s.mu.Unlock()

	s.router.UpdateConfig(cfg)
	// Apply the same discovery to the account on disk. Saving the in-memory
	// snapshot would drop a change another process stored while discovery ran.
	// A file this call creates did not exist yet, so the running config is the
	// one to write; there is no other process's edit to keep.
	_, _ = config.UpdateCreated(s.dataDir, func(disk *config.Config, created bool) error {
		if created {
			if snap != nil {
				*disk = *config.Clone(snap)
			}
			return nil
		}
		for i := range disk.Accounts {
			if disk.Accounts[i].ID != accountID {
				continue
			}
			if len(models) > 0 {
				disk.Accounts[i].MergeDiscoveredModels(models, disk.Accounts...)
			}
			disk.Accounts[i].MergeModelMeta(meta)
			disk.Accounts[i].MergeModelLabels(labels)
			if replaceEfforts {
				disk.Accounts[i].ReplaceModelEfforts(efforts)
			} else {
				disk.Accounts[i].MergeModelEfforts(efforts)
			}
			break
		}
		return nil
	})
}

// DiscoverAccountWithKey is DiscoverAccount for a draft account whose key is
// not stored yet.
func (s *Server) DiscoverAccountWithKey(ctx context.Context, acct config.AccountConfig, apiKey string) (backend.DiscoveryResult, error) {
	return s.backendFor(acct.Kind).Discover(ctx, acct, backend.DiscoverOptions{APIKey: apiKey})
}

type authCtxKey struct{}

type authPrincipal struct {
	KeyName string
	Role    string
	Client  *config.ClientKey // nil for primary LocalKey (admin)
}

func (s *Server) authenticateRequest(r *http.Request) (*authPrincipal, bool) {
	s.mu.RLock()
	primary := s.cfg.Server.LocalKey
	extra := append([]config.ClientKey(nil), s.cfg.Server.APIKeys...)
	s.mu.RUnlock()

	var token string
	if auth := r.Header.Get("Authorization"); auth != "" {
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			token = strings.TrimSpace(auth[7:])
		}
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("x-api-key"))
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Management-Key"))
	}
	if token == "" {
		return nil, false
	}
	if primary != "" && subtle.ConstantTimeCompare([]byte(token), []byte(primary)) == 1 {
		return &authPrincipal{KeyName: "primary", Role: config.KeyRoleAdmin}, true
	}
	for i := range extra {
		k := extra[i]
		if k.Disabled || k.Key == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(k.Key)) == 1 {
			cp := k
			return &authPrincipal{KeyName: k.Name, Role: k.EffectiveRole(), Client: &cp}, true
		}
	}
	return nil, false
}

func principalFromContext(ctx context.Context) *authPrincipal {
	p, _ := ctx.Value(authCtxKey{}).(*authPrincipal)
	return p
}

// authBlock reports a rate-limit wait for the IP, tolerating a server built
// without a limiter (tests that never reach auth).
func (s *Server) authBlock(ip string) (time.Duration, bool) {
	if s.authLimiter == nil {
		return 0, false
	}
	return s.authLimiter.block(ip)
}

func (s *Server) authFail(ip string) {
	if s.authLimiter != nil {
		s.authLimiter.recordFailure(ip)
	}
}

func (s *Server) authPass(ip string) {
	if s.authLimiter != nil {
		s.authLimiter.clear(ip)
	}
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if wait, blocked := s.authBlock(ip); blocked {
			s.blockedResponse(w, r, wait)
			return
		}
		p, ok := s.authenticateRequest(r)
		if !ok {
			s.authFail(ip)
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "Invalid or missing apx API key.")
			return
		}
		if p.Role == config.KeyRoleDashboard {
			s.authFail(ip)
			writeOpenAIError(w, http.StatusForbidden, "insufficient_scope", "This API key has 'dashboard' role, which is read-only; /v1 endpoints require a 'client' key.")
			return
		}
		s.authPass(ip)
		next(w, r.WithContext(context.WithValue(r.Context(), authCtxKey{}, p)))
	}
}

// rejectInsecureRemoteAdmin writes a 403 and returns true when remote access is
// enabled and the request reached apx over plaintext HTTP. Bearer keys must not
// cross an untrusted network unencrypted, so this runs before authentication.
func (s *Server) rejectInsecureRemoteAdmin(w http.ResponseWriter, r *http.Request) bool {
	cfg := s.Config()
	if cfg == nil || !cfg.Server.AllowRemote || isEncryptedAdminRequest(r) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	writeOpenAIError(w, http.StatusForbidden, "insecure_transport",
		"Remote admin access requires HTTPS or a local TLS proxy that forwards X-Forwarded-Proto: https. Plaintext remote requests are refused.")
	return true
}

func (s *Server) withDashboardReadAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.rejectInsecureRemoteAdmin(w, r) {
			return
		}
		ip := clientIP(r)
		if wait, blocked := s.authBlock(ip); blocked {
			s.blockedResponse(w, r, wait)
			return
		}
		p, ok := s.authenticateRequest(r)
		if !ok {
			s.authFail(ip)
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "Invalid or missing apx API key.")
			return
		}
		if p.Role != config.KeyRoleAdmin && p.Role != config.KeyRoleDashboard {
			s.authFail(ip)
			writeOpenAIError(w, http.StatusForbidden, "insufficient_scope", "This API key has 'client' role; dashboard endpoints require an 'admin' or 'dashboard' key.")
			return
		}
		s.authPass(ip)
		next(w, r.WithContext(context.WithValue(r.Context(), authCtxKey{}, p)))
	}
}

func (s *Server) withAdminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.rejectInsecureRemoteAdmin(w, r) {
			return
		}
		ip := clientIP(r)
		if wait, blocked := s.authBlock(ip); blocked {
			s.blockedResponse(w, r, wait)
			return
		}
		p, ok := s.authenticateRequest(r)
		if !ok {
			s.authFail(ip)
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "Invalid or missing apx API key.")
			return
		}
		if p.Role != config.KeyRoleAdmin {
			s.authFail(ip)
			writeOpenAIError(w, http.StatusForbidden, "insufficient_scope", "This API key has 'client' role; admin endpoints require an 'admin' key.")
			return
		}
		s.authPass(ip)
		next(w, r.WithContext(context.WithValue(r.Context(), authCtxKey{}, p)))
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	rep := s.LiveHealth()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":             "ok",
		"version":            Version,
		"commit":             Commit,
		"overall_health":     rep.Overall,
		"accounts_total":     rep.TotalCount,
		"accounts_healthy":   rep.HealthyCount,
		"accounts_unhealthy": rep.UnhealthyCount,
	})
}

func (s *Server) handleAdminHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.LiveHealth())
}

func (s *Server) handleAdminHealthCheck(w http.ResponseWriter, r *http.Request) {
	acctID := strings.TrimSpace(r.URL.Query().Get("account"))
	rep, err := s.CheckHealthNow(r.Context(), acctID)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "health_check_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleAdminWebChatStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.webchatBE.Status())
}

func webchatDaemonURL(cfg *config.Config) string {
	if cfg == nil || cfg.Server.Port <= 0 {
		return ""
	}
	host := strings.TrimSpace(cfg.Server.Bind)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Server.Port))
}

func (s *Server) handleAdminQuota(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.LiveQuota())
}

func (s *Server) handleAdminQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	acctID := strings.TrimSpace(r.URL.Query().Get("account"))
	rep, err := s.RefreshQuotaNow(r.Context(), acctID)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "quota_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleAdminState(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	cfg := s.cfg
	listenOn := s.listenOn
	running := s.running
	s.mu.RUnlock()

	role := ""
	if p := principalFromContext(r.Context()); p != nil {
		role = p.Role
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"running":         running,
		"role":            role,
		"address":         listenOn,
		"bind":            cfg.Server.Bind,
		"port":            cfg.Server.Port,
		"secrets_backend": s.secrets.Backend(),
		"accounts":        s.pool.Snapshots(),
		"banners":         s.pool.Banners(),
		"models_count":    len(s.router.ListChatModels(false)),
	})
}

func (s *Server) handleAdminLogs(w http.ResponseWriter, r *http.Request) {
	var entries []logbuf.Entry
	if s.logs != nil {
		entries = s.logs.Entries()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
	})
}

func (s *Server) handleAdminReload(w http.ResponseWriter, r *http.Request) {
	cfg, _, err := config.Load(s.dataDir)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "reload_error", err.Error())
		return
	}
	s.mu.Lock()
	prevAccounts := make(map[string]config.AccountConfig, len(s.cfg.Accounts))
	for _, a := range s.cfg.Accounts {
		prevAccounts[a.ID] = a
	}
	s.mu.Unlock()
	s.installConfig(cfg)
	// Stop stale ACP workers when an account is re-enabled or its profile mode changed so it picks up fresh auth.
	for _, a := range cfg.Accounts {
		if a.Kind != config.KindACP {
			continue
		}
		prev, existed := prevAccounts[a.ID]
		if !existed || (!prev.Enabled && a.Enabled) || prev.UseHostProfile != a.UseHostProfile || (prev.DisabledReason != "" && a.DisabledReason == "") {
			s.acpBE.StopAccount(a.ID)
		}
	}
	if s.logs != nil {
		s.logs.Info("system", fmt.Sprintf("hot-reloaded config (%d accounts, %d models)", len(cfg.Accounts), len(s.router.ListModels(false))))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "reloaded",
		"accounts": len(cfg.Accounts),
		"models":   len(s.router.ListModels(false)),
	})
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	models := s.router.ListModels(false)
	p := principalFromContext(r.Context())
	now := time.Now().Unix()
	data := make([]map[string]any, 0, len(models))
	for _, m := range models {
		if p != nil && p.Client != nil && !p.Client.AllowsModel(m.ID) {
			continue
		}
		if plan, err := s.router.Resolve(m.ID); err == nil && s.agentAccessError(p, plan) != nil {
			continue
		}
		owner := m.Backend
		if m.AccountName != "" {
			owner = m.Backend + "/" + m.AccountName
		}
		entry := map[string]any{
			"id":       m.ID,
			"object":   "model",
			"created":  now,
			"owned_by": owner,
		}
		entry["display_name"] = router.Label(m)
		if m.ModelType != "" {
			entry["model_type"] = m.ModelType
		}
		if len(m.Efforts) > 0 {
			entry["reasoning_efforts"] = m.Efforts
		}
		data = append(data, entry)
	}
	if decID := EffectiveDecisionModelID(s.Config().Decision); decID != "" {
		if p == nil || p.Client == nil || p.Client.AllowsModel(decID) {
			data = append(data, map[string]any{
				"id":           decID,
				"object":       "model",
				"created":      now,
				"owned_by":     "apx-decision",
				"display_name": "AgentPassage Auto Router",
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

type openAIChatRequest struct {
	Model           string            `json:"model"`
	Messages        []openAIMessage   `json:"messages"`
	Stream          bool              `json:"stream"`
	Temperature     *float64          `json:"temperature,omitempty"`
	MaxTokens       int               `json:"max_tokens,omitempty"`
	MaxCompTok      int               `json:"max_completion_tokens,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	User            string            `json:"user,omitempty"`
	ToolChoice      json.RawMessage   `json:"tool_choice,omitempty"`
	Tools           []json.RawMessage `json:"tools,omitempty"`
	Functions       []json.RawMessage `json:"functions,omitempty"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    json.RawMessage  `json:"content"`
	ToolCalls  []openAIToolCall `json:"tool_calls"`
	ToolCallID string           `json:"tool_call_id"`
}

func extractMessageContent(raw json.RawMessage) string {
	text, _ := parseContent(raw, "")
	return text
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxChatBodyBytes))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "failed to read request body")
		return
	}
	var req openAIChatRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON request body: "+err.Error())
		return
	}

	msgs := make([]backend.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		text, atts := parseContent(m.Content, "")
		msgs = append(msgs, backend.Message{
			Role:        m.Role,
			Content:     text,
			Attachments: atts,
			ToolCalls:   parseOpenAIToolCalls(m.ToolCalls),
			ToolCallID:  m.ToolCallID,
		})
	}
	tools, toolChoice := parseOpenAITools(req.Tools, req.ToolChoice)
	maxTok := req.MaxTokens
	if maxTok == 0 {
		maxTok = req.MaxCompTok
	}
	sessionKey := clientSessionKey(r)
	sharedSession := false
	if sessionKey == "" {
		sessionKey = strings.TrimSpace(req.User)
		sharedSession = true
	}
	project := projectFromRequest(r)
	sessionKey = sessionScope(principalFromContext(r.Context()), sessionKey)

	chatReq := backend.ChatRequest{
		Model:           req.Model,
		ReasoningEffort: router.NormalizeEffort(req.ReasoningEffort),
		Messages:        msgs,
		Stream:          req.Stream,
		Temperature:     req.Temperature,
		MaxTokens:       maxTok,
		SessionKey:      sessionKey,
		SharedSession:   sharedSession,
		Cwd:             headerFirst(r, "X-Apx-Cwd", "X-Acpx-Cwd"),
		HasTools:        len(req.Tools) > 0 || len(req.Functions) > 0,
		Tools:           tools,
		ToolChoice:      toolChoice,
		RawOpenAIBody:   rawBody,
	}
	setConversation(&chatReq, r)

	if resolved, reason, ok := s.ResolveDecisionModel(req.Model, chatReq); ok && resolved != "" {
		req.Model = resolved
		chatReq.Model = resolved
		w.Header().Set("X-Apx-Decision-Model", resolved)
		if reason != "" {
			w.Header().Set("X-Apx-Decision-Reason", reason)
		}
	}

	principal := principalFromContext(r.Context())
	if principal != nil && principal.Client != nil && !principal.Client.AllowsModel(req.Model) {
		writeOpenAIError(w, http.StatusForbidden, "model_not_allowed", fmt.Sprintf("API key %q is not allowed to access model %q.", principal.KeyName, req.Model))
		return
	}
	plan, err := s.router.ResolveForProject(req.Model, project)
	if err != nil {
		s.logRequest(r, req.Model, "", http.StatusNotFound, start, err)
		writeOpenAIError(w, http.StatusNotFound, "model_not_found", err.Error())
		return
	}
	if loopErr := checkLoopGuard(r, plan); loopErr != nil {
		s.logRequest(r, req.Model, plan.Backend, http.StatusLoopDetected, start, loopErr)
		writeOpenAIError(w, http.StatusLoopDetected, "loop_detected", loopErr.Error())
		return
	}
	if accessErr := s.agentAccessError(principal, plan); accessErr != nil {
		s.logRequest(r, req.Model, "", http.StatusForbidden, start, accessErr)
		writeOpenAIError(w, http.StatusForbidden, "model_not_allowed", accessErr.Error())
		return
	}
	if plan.IsEmbedding() {
		err := embeddingChatError(plan)
		s.logRequest(r, req.Model, plan.Backend, http.StatusBadRequest, start, err)
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if plan.IsImage() {
		s.handleImageChatCompletion(w, r, plan, project, principal, chatReq, start)
		return
	}
	chatReq.UpstreamModel = plan.UpstreamModel

	// Opt-in local LRU TTL response cache for non-streaming completions.
	useCache := !req.Stream && s.cache != nil && (strings.EqualFold(r.Header.Get("X-Apx-Cache"), "true") ||
		plan.Rule.Cache ||
		(s.Config().Cache.Enabled && req.Temperature != nil && *req.Temperature == 0))
	cacheKey := ""
	if useCache {
		cacheKey = cache.Key([]byte(req.Model), []byte(chatReq.ReasoningEffort), rawBody)
		if cached, hit := s.cache.Get(cacheKey); hit {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Apx-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cached)
			return
		}
		w.Header().Set("X-Apx-Cache", "MISS")
	}

	privSess := s.newPrivacySession()
	chatReq = applyPrivacyToRequest(privSess, chatReq)

	if req.Stream {
		s.executeOpenAIStream(w, r, plan, project, principal, chatReq, privSess, start)
		return
	}

	res := s.executeNonStreamWithFallback(r.Context(), plan, project, principal, chatReq)
	resp, acct, status, execErr := res.Resp, res.Account, res.Status, res.Err
	if execErr != nil {
		acctName := ""
		backendID := plan.Backend
		if acct != nil {
			acctName = acct.Backend + "/" + acct.Name
			backendID = acct.Backend
		}
		s.logRequest(r, req.Model, acctName, status, start, execErr)
		s.recordUsageForRequest(r, req.Model, acctName, backendID, status, start, backend.Usage{}, false, res.AccountSwitch)
		writeOpenAIError(w, status, "backend_error", execErr.Error())
		return
	}
	if privSess != nil {
		resp.Content = privSess.RestoreText(resp.Content)
		s.recordPrivacyHeader(w, privSess, res.UsedModel)
	}

	acctName := acct.Backend + "/" + acct.Name
	setRouteHeaders(w, acctName, res.UsedModel, res.FallbackFrom, project, resp.ToolsIgnored, resp.SessionID)

	u := resp.Usage
	est := false
	if u.TotalTokens == 0 {
		u.PromptTokens = estimateMessagesTokens(chatReq.Messages)
		u.CompletionTokens = usage.EstimateTokens(resp.Content)
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
		est = true
	}
	s.recordUsageForRequest(r, res.UsedModel, acctName, acct.Backend, http.StatusOK, start, u, est, res.AccountSwitch)

	message := map[string]any{"role": "assistant", "content": resp.Content}
	if len(resp.ToolCalls) > 0 {
		message["tool_calls"] = openAIToolCallsOut(resp.ToolCalls, privSess)
		if strings.TrimSpace(resp.Content) == "" {
			message["content"] = nil
		}
	}

	id := resp.ID
	if id == "" {
		id = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   req.Model,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       message,
				"finish_reason": resp.FinishReason,
			},
		},
		"usage": resp.Usage,
	}
	s.logRequest(r, req.Model, acctName, http.StatusOK, start, nil)
	if useCache && cacheKey != "" {
		if rawOut, err := json.Marshal(out); err == nil {
			s.cache.Set(cacheKey, rawOut, 0)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) newPrivacySession() *privacy.Session {
	s.mu.RLock()
	f := s.privacy
	s.mu.RUnlock()
	if f == nil {
		return nil
	}
	return f.NewSession()
}

func applyPrivacyToRequest(sess *privacy.Session, req backend.ChatRequest) backend.ChatRequest {
	if sess == nil {
		return req
	}
	req.Messages = sess.RedactMessages(req.Messages)
	if len(req.RawOpenAIBody) > 0 {
		req.RawOpenAIBody = sess.RedactRawOpenAIBody(req.RawOpenAIBody)
	}
	return req
}

func (s *Server) recordPrivacyHeader(w http.ResponseWriter, sess *privacy.Session, model string) {
	if sess == nil {
		return
	}
	if hdr := sess.HeaderValue(); hdr != "" {
		if w != nil {
			w.Header().Set("X-Apx-Redacted", hdr)
		}
		if s.logs != nil {
			s.logs.Info("privacy", fmt.Sprintf("redacted & restored (%s) for %s", hdr, model))
		}
	}
}

func (s *Server) executeNonStream(ctx context.Context, plan *router.Plan, req backend.ChatRequest) (*backend.ChatResponse, *config.AccountConfig, int, accountSwitch, error) {
	tried := make(map[string]bool)
	var lastAcct *config.AccountConfig
	var lastErr error
	var lastSwitch accountSwitch
	var firstAcctName string
	var pinnedPrev string

	for attempt := 0; attempt < max(len(plan.CandidateIDs), 1); attempt++ {
		lease, err := s.pool.Acquire(s.poolSelectRequest(ctx, plan, req.SessionKey, tried))
		if err != nil {
			if pinnedPrev == "" && req.SessionKey != "" {
				pinnedPrev = s.pool.PinnedAccountName(req.SessionKey, plan.CandidateIDs)
			}
			if lastErr != nil {
				return nil, lastAcct, httpStatusFromError(lastErr), lastSwitch, lastErr
			}
			return nil, nil, httpStatusFromPoolError(err), accountSwitch{PrevAccount: pinnedPrev}, err
		}

		acct := lease.Account
		acctName := acct.Backend + "/" + acct.Name
		if firstAcctName == "" {
			firstAcctName = acctName
		}
		if pinnedPrev == "" && lease.PrevAccount != "" {
			pinnedPrev = lease.PrevAccount
		}
		lastSwitch = resolveAccountSwitch(acctName, pinnedPrev, firstAcctName)
		lastAcct = &acct
		tried[acct.ID] = true

		acctReq := applyRouteDefaults(req, plan.Rule)
		acctReq.UpstreamModel = router.ResolveAccountEffortModel(acct, req.UpstreamModel, acctReq.ReasoningEffort)

		callStart := time.Now()
		endAct := s.beginLimitActivity(acct.ID, acctReq.UpstreamModel)
		resp, callErr := s.backendFor(acct.Kind).Complete(ctx, acct, acctReq)
		endAct()
		lease.Release()

		if callErr == nil {
			s.pool.RecordSuccess(acct.ID)
			s.pool.PinSession(req.SessionKey, acct.ID)
			s.pool.RecordLatency(acct.ID, time.Since(callStart).Milliseconds())
			return resp, &acct, http.StatusOK, lastSwitch, nil
		}

		lastErr = callErr
		allowFailover := s.recordFailure(ctx, acct.ID, plan, callErr)
		if !allowFailover {
			return nil, &acct, httpStatusFromError(callErr), lastSwitch, callErr
		}
	}
	if lastErr == nil {
		lastErr = pool.ErrNoAvailableAccount
	}
	return nil, lastAcct, httpStatusFromError(lastErr), lastSwitch, lastErr
}

func (s *Server) executeOpenAIStream(w http.ResponseWriter, r *http.Request, primaryPlan *router.Plan, project string, principal *authPrincipal, req backend.ChatRequest, privSess *privacy.Session, start time.Time) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeOpenAIError(w, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}

	headersSent := false
	var compID string
	var created int64
	var finishedSent bool
	var toolCalls *toolStream
	var pendingLeadingWS strings.Builder
	sawText := false
	sawToolCalls := false

	sendHeaders := func(attempt streamAttempt, toolsIgnored bool, sessionID string) {
		if headersSent {
			return
		}
		headersSent = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		setRouteHeaders(w, attempt.AccountName, attempt.UsedModel, attempt.FallbackFrom, project, toolsIgnored, sessionID)
		s.recordPrivacyHeader(w, privSess, attempt.UsedModel)
		w.WriteHeader(http.StatusOK)
		writeSSE(w, map[string]any{
			"id":      compID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   attempt.UsedModel,
			"choices": []map[string]any{
				{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil},
			},
		})
		flusher.Flush()
	}

	res, err := s.executeStream(r.Context(), streamTurnOptions{
		PrimaryPlan: primaryPlan,
		Project:     project,
		Principal:   principal,
		Req:         req,
		PrivSess:    privSess,
		LogFallback: true,
		CheckPlan:   func(plan *router.Plan) error { return checkLoopGuard(r, plan) },
		Committed:   func() bool { return headersSent },
		OnAttempt: func(_ streamAttempt) {
			if !headersSent {
				compID = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
				created = time.Now().Unix()
				finishedSent = false
				toolCalls = &toolStream{priv: privSess}
				pendingLeadingWS.Reset()
				sawText = false
				sawToolCalls = false
			}
		},
		OnChunk: func(attempt streamAttempt, ch backend.StreamChunk) error {
			if len(ch.ToolCalls) > 0 {
				sawToolCalls = true
			}
			// Some models (DeepSeek V4.1 Flash) send a whitespace-only content
			// delta on every tool round. Hold leading whitespace until we know
			// whether this round has real text or is only tool calls, so tool
			// rounds do not create an empty assistant message in ACP hosts.
			if ch.Delta != "" && !sawText {
				if strings.TrimSpace(ch.Delta) == "" {
					pendingLeadingWS.WriteString(ch.Delta)
					ch.Delta = ""
				} else {
					ch.Delta = pendingLeadingWS.String() + ch.Delta
					pendingLeadingWS.Reset()
					sawText = true
				}
			}
			if ch.FinishReason != "" && pendingLeadingWS.Len() > 0 {
				if !sawToolCalls {
					ch.Delta = pendingLeadingWS.String() + ch.Delta
				}
				pendingLeadingWS.Reset()
			}
			if ch.Delta == "" && ch.Reasoning == "" && ch.FinishReason == "" && ch.Usage == nil && len(ch.ToolCalls) == 0 {
				return nil
			}
			sendHeaders(attempt, ch.ToolsIgnored, ch.SessionID)
			delta := map[string]any{}
			calls := toolCalls.push(ch.ToolCalls)
			if ch.FinishReason != "" {
				calls = append(calls, toolCalls.flush()...)
			}
			if len(calls) > 0 {
				delta["tool_calls"] = calls
			}
			if ch.Delta != "" {
				delta["content"] = ch.Delta
			}
			if ch.Reasoning != "" {
				delta["reasoning_content"] = ch.Reasoning
			}
			if len(delta) == 0 && ch.FinishReason == "" && ch.Usage == nil {
				return nil
			}
			var fr any = nil
			if ch.FinishReason != "" {
				fr = ch.FinishReason
				finishedSent = true
			}
			payload := map[string]any{
				"id":      compID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   attempt.UsedModel,
				"choices": []map[string]any{
					{"index": 0, "delta": delta, "finish_reason": fr},
				},
			}
			if ch.Usage != nil {
				payload["usage"] = ch.Usage
			}
			writeSSE(w, payload)
			flusher.Flush()
			return nil
		},
	})

	if err == nil {
		sendHeaders(res.attempt, res.attempt.Account.Kind == config.KindACP && req.HasTools, "")
		if pendingLeadingWS.Len() > 0 && !sawToolCalls {
			writeSSE(w, map[string]any{
				"id":      compID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   res.model,
				"choices": []map[string]any{
					{"index": 0, "delta": map[string]any{"content": pendingLeadingWS.String()}, "finish_reason": nil},
				},
			})
			pendingLeadingWS.Reset()
			flusher.Flush()
		}
		if !finishedSent {
			writeSSE(w, map[string]any{
				"id":      compID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   res.model,
				"choices": []map[string]any{
					{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"},
				},
			})
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
		var streamUsage backend.Usage
		if res.usage != nil {
			streamUsage = *res.usage
		}
		est := false
		if streamUsage.TotalTokens == 0 {
			streamUsage.PromptTokens = estimateMessagesTokens(req.Messages)
			streamUsage.CompletionTokens = (res.replyLen + 3) / 4
			streamUsage.TotalTokens = streamUsage.PromptTokens + streamUsage.CompletionTokens
			est = true
		}
		s.recordUsageForRequest(r, res.model, res.account, res.backendID, http.StatusOK, start, streamUsage, est, res.accountSwitch)
		s.logRequest(r, res.model, res.account, http.StatusOK, start, nil)
		return
	}

	if headersSent {
		// Cannot retry after streaming started; report the error and close.
		s.logRequest(r, res.model, res.account, httpStatusFromError(err), start, err)
		writeSSE(w, map[string]any{
			"error": map[string]any{"type": "upstream_error", "message": err.Error()},
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}

	status, failure := finalFailure(err)
	s.logRequest(r, req.Model, res.account, status, start, failure)
	writeOpenAIError(w, status, "backend_error", failure.Error())
}

func (s *Server) recordUsageForRequest(r *http.Request, model, acct, backendID string, status int, start time.Time, u backend.Usage, estimated bool, sw ...accountSwitch) {
	if s.usage == nil {
		return
	}
	var switched accountSwitch
	if len(sw) > 0 && sw[0].Switched {
		switched = sw[0]
	}
	keyName := "local-admin"
	keyID := ""
	if r != nil {
		if p := principalFromContext(r.Context()); p != nil {
			if p.KeyName != "" {
				keyName = p.KeyName
			}
			if p.Client != nil {
				keyID = p.Client.ID
			}
		}
	}
	endpoint := ""
	if r != nil {
		endpoint = r.URL.Path
	}
	s.usage.Record(usage.Record{
		Time:             s.now(),
		Account:          acct,
		Backend:          backendID,
		Model:            model,
		Endpoint:         endpoint,
		APIKey:           keyName,
		APIKeyID:         keyID,
		Project:          projectFromRequest(r),
		Status:           status,
		DurationMs:       time.Since(start).Milliseconds(),
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
		Estimated:        estimated,
		AccountSwitched:  switched.Switched,
		PrevAccount:      switched.PrevAccount,
	})
}

// recordMediaUsage records a successful image or audio request. Media requests
// carry no tokens, so the cost comes from the model's flat per-request price.
func (s *Server) recordMediaUsage(r *http.Request, model, acct, backendID string, status int, start time.Time) {
	s.recordUsageForRequest(r, model, acct, backendID, status, start, backend.Usage{}, true)
}

func estimateMessagesTokens(msgs []backend.Message) int {
	total := 0
	for _, m := range msgs {
		total += usage.EstimateTokens(m.Content)
	}
	return total
}

func (s *Server) logRequest(r *http.Request, model, acct string, status int, start time.Time, err error) {
	if s.logs == nil {
		return
	}
	lvl := logbuf.LevelInfo
	errStr := ""
	if err != nil {
		lvl = logbuf.LevelError
		errStr = err.Error()
	} else if status >= 400 {
		lvl = logbuf.LevelWarn
	}
	s.logs.Add(logbuf.Entry{
		Time:       time.Now(),
		Level:      lvl,
		Kind:       "request",
		Method:     r.Method,
		Path:       r.URL.Path,
		Model:      model,
		Account:    acct,
		Status:     status,
		DurationMs: time.Since(start).Milliseconds(),
		Error:      errStr,
	})
}

// recordFailure notes a failed call against the account and reports whether the
// request may try another one. A caller that gave up costs the account nothing.
func (s *Server) recordFailure(ctx context.Context, accountID string, plan *router.Plan, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	return s.pool.RecordErrorForGroup(accountID, quota.GroupForModel(plan.Backend, plan.UpstreamModel), err, plan.Rule)
}

// finalFailure is the status and error to report once every candidate failed.
func finalFailure(lastErr error) (int, error) {
	if lastErr == nil {
		lastErr = pool.ErrNoAvailableAccount
	}
	if errors.Is(lastErr, pool.ErrNoAvailableAccount) || errors.Is(lastErr, pool.ErrStrategyOptInNeeded) {
		return httpStatusFromPoolError(lastErr), lastErr
	}
	return httpStatusFromError(lastErr), lastErr
}

func httpStatusFromPoolError(err error) int {
	if errors.Is(err, pool.ErrUsageLimit) {
		return http.StatusTooManyRequests
	}
	if errors.Is(err, pool.ErrStrategyOptInNeeded) {
		return http.StatusForbidden
	}
	return http.StatusServiceUnavailable
}

func httpStatusFromError(err error) int {
	if be, ok := backend.AsBackendError(err); ok {
		if be.StatusCode >= 400 {
			return be.StatusCode
		}
		switch be.Kind {
		case backend.ErrKindRateLimit:
			return http.StatusTooManyRequests
		case backend.ErrKindAuth, backend.ErrKindRestricted:
			return http.StatusUnauthorized
		case backend.ErrKindClient:
			return http.StatusBadRequest
		}
	}
	return http.StatusBadGateway
}

// setRouteHeaders reports how a chat request was routed.
func setRouteHeaders(w http.ResponseWriter, account, model, fallbackFrom, project string, toolsIgnored bool, sessionID string) {
	h := w.Header()
	h.Set("X-Apx-Account", account)
	h.Set("X-Apx-Model", model)
	if fallbackFrom != "" {
		h.Set("X-Apx-Fallback-From", fallbackFrom)
	}
	if project != "" {
		h.Set("X-Apx-Project", project)
	}
	if toolsIgnored {
		h.Set("X-Apx-Tools-Ignored", "true")
	}
	if sessionID != "" {
		h.Set("X-Apx-Session-Id", sessionID)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSSE(w io.Writer, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
}

func writeOpenAIError(w http.ResponseWriter, status int, errType, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    errType,
		},
	})
}

// setConversation tells providers that want a session header which
// conversation this is: the session header the client sent for them, and the
// session the client named, when it named one rather than an end user.
func setConversation(req *backend.ChatRequest, r *http.Request) {
	if req.SessionKey != "" && !req.SharedSession {
		req.Conversation = req.SessionKey
	}
	for _, name := range descriptors.SessionHeaders() {
		if v := strings.TrimSpace(r.Header.Get(name)); v != "" {
			if req.ProviderSessions == nil {
				req.ProviderSessions = make(map[string]string)
			}
			req.ProviderSessions[strings.ToLower(name)] = v
		}
	}
}

// clientSessionHeaders are the session headers Codex and Claude Code send
// with their own API requests, read from their shipped code on 2026-11-30:
// Codex sends `session-id` (with `thread-id`) on its Responses API requests,
// and Claude Code sends `X-Claude-Code-Session-Id` with every Anthropic API
// request.
var clientSessionHeaders = []string{"session-id", "thread-id", "X-Claude-Code-Session-Id"}

// clientSessionKey names the conversation from the client's own session
// header when it named none of apx's.
func clientSessionKey(r *http.Request) string {
	return headerFirst(r, append([]string{"X-Apx-Session", "X-Acpx-Session"}, clientSessionHeaders...)...)
}

func headerFirst(r *http.Request, names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(r.Header.Get(n)); v != "" {
			return v
		}
	}
	return ""
}

func checkLoopGuard(r *http.Request, plan *router.Plan) error {
	if hopRaw := headerFirst(r, "X-Apx-Hop", "X-Acpx-Hop"); hopRaw != "" {
		if hop, err := strconv.Atoi(hopRaw); err == nil && hop >= 2 {
			return fmt.Errorf("recursive apx loop detected (X-Apx-Hop=%d)", hop)
		}
	}
	client := strings.ToLower(headerFirst(r, "X-Apx-Client", "X-Acpx-Client"))
	if client != "" && plan.Backend != "" && client == strings.ToLower(plan.Backend) {
		return fmt.Errorf("loop prevented: client %q cannot route back into backend %q", client, plan.Backend)
	}
	return nil
}
