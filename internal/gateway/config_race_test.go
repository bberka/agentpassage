package gateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// Readers snapshot the server config pointer and then read its fields without
// holding the server lock. Reloading must swap that pointer. Overwriting the
// struct in place is a race under -race.
func TestConfigReloadDoesNotRaceWithReaders(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "race-key"
	cfg.Alerts.Enabled = false
	cfg.Alerts.Desktop = false
	cfg.Health.Enabled = false
	cfg.Accounts = []config.AccountConfig{{
		ID: "a", Name: "one", Kind: config.KindAPIKey, Backend: "prov", Enabled: true,
		BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthBearer,
		Models: []string{"m"}, MaxConcurrency: 2,
	}}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	gw := gateway.New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	var sink atomic.Int64
	errCh := make(chan error, 1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		on := true
		for ctx.Err() == nil {
			next := config.Clone(gw.Config())
			if next == nil || len(next.Accounts) == 0 {
				continue
			}
			on = !on
			if on {
				next.Accounts[0].Name = "one"
				next.Accounts[0].MaxConcurrency = 2
			} else {
				next.Accounts[0].Name = "two"
				next.Accounts[0].MaxConcurrency = 7
			}
			next.Accounts[0].Models = []string{"m", next.Accounts[0].Name}
			if err := gw.ReloadConfig(next); err != nil && ctx.Err() == nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
		}
	}()

	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client := &http.Client{Timeout: time.Second}
			body := `{"model":"prov/m","messages":[{"role":"user","content":"hi"}]}`
			for ctx.Err() == nil {
				req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", strings.NewReader(body))
				if err != nil {
					return
				}
				req.Header.Set("Authorization", "Bearer race-key")
				res, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, res.Body)
					res.Body.Close()
				}
				cur := gw.Config()
				if cur == nil || len(cur.Accounts) == 0 {
					continue
				}
				acct := cur.Accounts[0]
				n := int64(len(acct.Name) + len(acct.Models) + acct.MaxConcurrency)
				if acct.Enabled {
					n++
				}
				n += int64(len(cur.Server.LocalKey))
				sink.Add(n)
			}
		}()
	}

	time.Sleep(400 * time.Millisecond)
	cancel()
	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatal(err)
	default:
	}
	if sink.Load() == 0 {
		t.Fatal("readers never observed the config")
	}
}
