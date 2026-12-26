package acpbridge

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/testaddr"
)

// An ACP turn for a model of a stopped local server starts the server.
func TestACPTurnStartsAStoppedLocalServer(t *testing.T) {
	addr := testaddr.Free(t)
	runs := filepath.Join(t.TempDir(), "runs")
	t.Setenv(startHelperEnv, runs) // makes this test binary the start command, see TestMain
	ran := func() int {
		data, _ := os.ReadFile(runs)
		return strings.Count(string(data), "run\n")
	}

	dir := t.TempDir()
	cfg := config.Default()
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
	cfg.Accounts = []config.AccountConfig{{
		ID: "ollama-local", Name: "local", Kind: config.KindAPIKey, Backend: "ollama", Enabled: true,
		BaseURL: "http://" + addr + "/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
		Models: []string{"m"}, MaxConcurrency: 4, StartCommand: []string{os.Args[0]},
	}}
	gw := gateway.New(dir, cfg, secrets.NewFileOnly(dir), mustRegistry(dir), nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })
	t.Cleanup(gw.StopStartCommands)

	go func() {
		for deadline := time.Now().Add(10 * time.Second); ran() == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				return // the turn fails the test
			}
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			return
		}
		upstream := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"from-local\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		})}
		t.Cleanup(func() { _ = upstream.Close() })
		_ = upstream.Serve(l)
	}()

	var out strings.Builder
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		sid, _ := readLine()["result"].(map[string]any)["sessionId"].(string)
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":"ollama/m"}}`, sid))
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"hello"}]}}`, sid))
		for {
			m := readLine()
			raw, _ := json.Marshal(m)
			out.Write(raw)
			if id, ok := m["id"].(float64); ok && id == 4 {
				break
			}
		}
	})
	if !strings.Contains(out.String(), "from-local") {
		t.Fatalf("turn did not get the local server's answer:\n%s", out.String())
	}
	if ran() != 1 {
		t.Errorf("start command ran %d times, want 1", ran())
	}
}

func mustRegistry(dir string) *descriptors.Registry {
	reg, _ := descriptors.LoadRegistry(dir)
	return reg
}
