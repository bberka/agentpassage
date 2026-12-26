package gateway

import (
	"context"
	"fmt"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gc"
)

var (
	autoGCInitialDelay = 5 * time.Minute
	autoGCRunner       = gc.RunSafeLocked
)

func (s *Server) startAutoGCIfEnabled() {
	s.mu.Lock()
	if !s.running || s.attached || s.cfg == nil || !s.cfg.GC.Enabled || s.gcStop != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	s.gcStop = cancel
	s.gcWake = wake
	s.gcWG.Add(1)
	s.mu.Unlock()

	go s.gcLoop(ctx, wake)
}

func (s *Server) stopAutoGC() {
	s.mu.Lock()
	cancel := s.gcStop
	s.gcStop = nil
	s.gcWake = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.gcWG.Wait()
}

func (s *Server) syncAutoGC(cfg *config.Config) {
	if cfg == nil {
		return
	}
	if !cfg.GC.Enabled {
		s.stopAutoGC()
		return
	}
	s.mu.Lock()
	running := s.running && !s.attached
	started := s.gcStop != nil
	wake := s.gcWake
	s.mu.Unlock()
	if !running {
		return
	}
	if started {
		select {
		case wake <- struct{}{}:
		default:
		}
		return
	}
	s.startAutoGCIfEnabled()
}

func (s *Server) gcLoop(ctx context.Context, wake <-chan struct{}) {
	defer s.gcWG.Done()

	wait := autoGCInitialDelay
	timer := time.NewTimer(wait)
	defer timer.Stop()

	ran := false
	var lastRun time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			if !ran {
				continue
			}
			interval := s.gcConfig().Interval()
			remaining := max(lastRun.Add(interval).Sub(s.now()), 0)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(remaining)
		case <-timer.C:
			gcCfg := s.gcConfig()
			if !gcCfg.Enabled {
				return
			}
			rep, ok := autoGCRunner(s.dataDir, gcCfg.EffectiveOrphanAgeHours(), gcCfg.EffectiveKeepBackups(), s.now())
			if ok && (rep.Removed > 0 || rep.Failed > 0) && s.logs != nil {
				s.logs.Info("gc", fmt.Sprintf("auto-gc removed %d file(s), reclaimed %s (%d skipped)",
					rep.Removed, gc.FormatBytes(rep.Reclaimed), rep.Failed))
			}
			ran = true
			lastRun = s.now()
			timer.Reset(gcCfg.Interval())
		}
	}
}

func (s *Server) gcConfig() config.GCConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil {
		return config.GCConfig{}
	}
	return s.cfg.GC
}
