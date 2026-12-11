package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestHelperProbeGateACPProcess is a fake ACP agent that reads its advertised model
// list from APX_TEST_MODEL_LIST and appends one line to APX_TEST_SWITCH_LOG per
// model-switch RPC so tests can assert periodic effort probe gating.
func TestHelperProbeGateACPProcess(t *testing.T) {
	modelListFile := os.Getenv("APX_TEST_MODEL_LIST")
	switchLogFile := os.Getenv("APX_TEST_SWITCH_LOG")
	if modelListFile == "" || switchLogFile == "" {
		return
	}

	scanner := bufio.NewScanner(os.Stdin)
	writer := bufio.NewWriter(os.Stdout)
	writeMsg := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = writer.Write(append(b, '\n'))
		_ = writer.Flush()
	}

	readModels := func() []string {
		b, _ := os.ReadFile(modelListFile)
		var out []string
		for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
		return out
	}

	modelOpt := func(cur string, ids []string) map[string]any {
		opts := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			opts = append(opts, map[string]string{"value": id, "name": id})
		}
		return map[string]any{
			"id":           "model",
			"category":     "model",
			"currentValue": cur,
			"options":      opts,
		}
	}
	effortOpt := func(vals ...string) map[string]any {
		opts := make([]map[string]string, 0, len(vals))
		for _, v := range vals {
			opts = append(opts, map[string]string{"value": v, "name": v})
		}
		return map[string]any{
			"id":           "thought_level",
			"category":     "thought_level",
			"currentValue": vals[0],
			"options":      opts,
		}
	}

	type rpcMsg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method,omitempty"`
		Params  json.RawMessage `json:"params,omitempty"`
		Result  json.RawMessage `json:"result,omitempty"`
	}

	for scanner.Scan() {
		var msg rpcMsg
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			res, _ := json.Marshal(map[string]any{"protocolVersion": 1})
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
		case "session/new":
			ids := readModels()
			res, _ := json.Marshal(map[string]any{
				"sessionId": "gate-sess",
				"configOptions": []map[string]any{
					modelOpt("default", append([]string{"default"}, ids...)),
				},
			})
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if p.ConfigID == "model" {
				f, err := os.OpenFile(switchLogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
				if err == nil {
					_, _ = f.WriteString(p.Value + "\n")
					_ = f.Close()
				}
				ids := readModels()
				cfgOpts := []map[string]any{
					modelOpt(p.Value, append([]string{"default"}, ids...)),
					effortOpt("low", "high"),
				}
				res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
				writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
				continue
			}
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
		case "session/close":
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
		}
	}
}

func TestHealthRefreshGatesPeriodicEffortProbing(t *testing.T) {
	dataDir := t.TempDir()
	modelListFile := filepath.Join(dataDir, "models.txt")
	switchLogFile := filepath.Join(dataDir, "switches.log")
	if err := os.WriteFile(modelListFile, []byte("sonnet\nopus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:            "claude-gated",
			Name:          "gated",
			Kind:          config.KindACP,
			Backend:       "claude",
			Enabled:       true,
			ExposeMode:    config.ExposePool,
			CustomCommand: []string{exe, "-test.run=TestHelperProbeGateACPProcess"},
			CustomEnv: map[string]string{
				"APX_TEST_MODEL_LIST": modelListFile,
				"APX_TEST_SWITCH_LOG": switchLogFile,
			},
		},
	}

	reg, _ := descriptors.LoadRegistry(dataDir)
	sec := secrets.NewFileOnly(dataDir)
	logs := logbuf.New(50, dataDir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := New(dataDir, cfg, sec, reg, logs)
	t.Cleanup(srv.ACP().Close)

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	srv.now = func() time.Time { return now }

	countSwitches := func() int {
		b, err := os.ReadFile(switchLogFile)
		if err != nil {
			return 0
		}
		trimmed := strings.TrimSpace(string(b))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}

	// Pass 1: empty stored efforts -> probes both models.
	if _, err := srv.CheckHealthNow(context.Background(), ""); err != nil {
		t.Fatalf("CheckHealthNow(pass 1) failed: %v", err)
	}
	if got := countSwitches(); got != 2 {
		t.Fatalf("pass 1: expected 2 model switches, got %d", got)
	}

	// Pass 2: 5 minutes later, same model list -> skips probing (0 new switches).
	now = now.Add(5 * time.Minute)
	if _, err := srv.CheckHealthNow(context.Background(), ""); err != nil {
		t.Fatalf("CheckHealthNow(pass 2) failed: %v", err)
	}
	if got := countSwitches(); got != 2 {
		t.Fatalf("pass 2: expected periodic refresh to skip probing, got %d switches", got)
	}

	// Pass 3: model list changes -> probes all 3 models.
	if err := os.WriteFile(modelListFile, []byte("sonnet\nopus\nhaiku\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	if _, err := srv.CheckHealthNow(context.Background(), ""); err != nil {
		t.Fatalf("CheckHealthNow(pass 3) failed: %v", err)
	}
	if got := countSwitches(); got != 5 {
		t.Fatalf("pass 3: expected probe on model list change (+3 switches = 5), got %d", got)
	}

	// Pass 4: 24 hours later, same model list -> probes again.
	now = now.Add(24 * time.Hour)
	if _, err := srv.CheckHealthNow(context.Background(), ""); err != nil {
		t.Fatalf("CheckHealthNow(pass 4) failed: %v", err)
	}
	if got := countSwitches(); got != 8 {
		t.Fatalf("pass 4: expected daily probe (+3 switches = 8), got %d", got)
	}

	// Pass 5: explicit refresh (like `apx models refresh` or TUI fetch) always probes.
	acct := *srv.Config().FindAccount("claude-gated")
	if _, err := srv.DiscoverAccount(context.Background(), acct, nil); err != nil {
		t.Fatalf("DiscoverAccount(explicit) failed: %v", err)
	}
	if got := countSwitches(); got != 11 {
		t.Fatalf("pass 5: expected explicit refresh to probe (+3 switches = 11), got %d", got)
	}

	// A reload that drops stored efforts forgets the probe time. The next
	// refresh probes again instead of waiting out the day. ApplyLoadedConfig
	// is the bridge watcher path and must clear the time too.
	cleared := config.Clone(srv.Config())
	if a := cleared.FindAccount("claude-gated"); a != nil {
		a.ModelEfforts = nil
	}
	srv.ApplyLoadedConfig(cleared)
	now = now.Add(5 * time.Minute)
	if _, err := srv.CheckHealthNow(context.Background(), ""); err != nil {
		t.Fatalf("CheckHealthNow(after effort clear) failed: %v", err)
	}
	if got := countSwitches(); got != 14 {
		t.Fatalf("reload with no stored efforts: expected a new probe (+3 switches = 14), got %d", got)
	}
}
