package gateway

import (
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestPersistAccountMetadataDoesNotRaceWithConfigReaders(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "openai-a",
			Name:    "a",
			Kind:    config.KindAPIKey,
			Backend: "openai",
			Enabled: true,
			Models:  []string{"gpt-4o"},
		},
	}
	reg, err := descriptors.LoadRegistry(dir)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	s := New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)

	// Capture a snapshot before mutations; readers using it must not race with
	// persistAccountMetadata replacing s.cfg with a cloned config.
	prevCfg := s.Config()
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				_ = len(prevCfg.Accounts)
				_ = s.Config().Accounts[0].ID
			}
		}
	}()

	s.persistAccountMetadata("openai-a", []string{"gpt-4o", "gpt-4o-mini"}, nil, nil, false, nil)
	close(done)
	wg.Wait()

	if len(prevCfg.Accounts[0].Models) != 1 {
		t.Fatalf("prevCfg was mutated: models = %v", prevCfg.Accounts[0].Models)
	}
	if len(s.Config().Accounts[0].Models) != 2 {
		t.Fatalf("new cfg models = %v, want 2 entries", s.Config().Accounts[0].Models)
	}
}
