package acpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

func init() {
	if os.Getenv("APX_TEST_FAKE_HARNESS") == "1" {
		runFakeACPHarness()
		os.Exit(0)
	}
}

// runFakeACPHarness implements a minimal ACP agent subprocess for tests.
// On session/prompt it reads the synced apx provider config (OpenCode or Pi),
// calls back into apx's loopback /v1/chat/completions endpoint, and streams
// the upstream reply back over ACP.
func runFakeACPHarness() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	write := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	currentModel := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || len(msg.ID) == 0 {
			continue
		}
		switch msg.Method {
		case "initialize":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "fake-harness", "version": "1.0"},
				},
			})
		case "session/new":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"sessionId": "harness-sess-1",
					"models": map[string]any{
						"currentModelId": "default",
						"availableModels": []map[string]any{
							{"modelId": "apx/deepseek/deepseek-chat", "name": "DeepSeek Chat"},
						},
					},
				},
			})
		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			currentModel = p.ModelID
			write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			reply := fakeHarnessCallAPX(currentModel)
			write(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content": map[string]any{
							"type": "text",
							"text": reply,
						},
					},
				},
			})
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"stopReason": "end_turn"},
			})
		default:
			write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		}
	}
}

func fakeHarnessCallAPX(harnessModel string) string {
	var baseURL, apiKey string
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		if raw, err := os.ReadFile(filepath.Join(xdg, "opencode", "opencode.json")); err == nil {
			var doc struct {
				Provider map[string]struct {
					Options struct {
						BaseURL string `json:"baseURL"`
						APIKey  string `json:"apiKey"`
					} `json:"options"`
				} `json:"provider"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				baseURL = doc.Provider["apx"].Options.BaseURL
				apiKey = doc.Provider["apx"].Options.APIKey
			}
		}
	}
	if baseURL == "" {
		if piDir := os.Getenv("PI_CODING_AGENT_DIR"); piDir != "" {
			if raw, err := os.ReadFile(filepath.Join(piDir, "models.json")); err == nil {
				var doc struct {
					Providers map[string]struct {
						BaseURL string `json:"baseUrl"`
						APIKey  string `json:"apiKey"`
					} `json:"providers"`
				}
				if json.Unmarshal(raw, &doc) == nil {
					baseURL = doc.Providers["apx"].BaseURL
					apiKey = doc.Providers["apx"].APIKey
				}
			}
		}
	}
	if baseURL == "" {
		return "harness-direct:" + harnessModel
	}
	upstreamModel := strings.TrimPrefix(harnessModel, "apx/")
	body, _ := json.Marshal(map[string]any{
		"model":    upstreamModel,
		"messages": []map[string]string{{"role": "user", "content": "ping"}},
		"stream":   false,
	})
	req, _ := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "harness-http-err:" + err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &out) == nil && len(out.Choices) > 0 {
		return fmt.Sprintf("via-harness(%s): %s", harnessModel, out.Choices[0].Message.Content)
	}
	return fmt.Sprintf("harness-bad-resp(%d): %s", resp.StatusCode, string(raw))
}

func TestAPIKeyHarnessEndToEndLoopback(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hello from upstream deepseek"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_local_harness_test"
	cfg.ACP.APIKeyHarnessAccount = "opencode-default"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:             "ds",
			Name:           "main",
			Kind:           config.KindAPIKey,
			Backend:        "deepseek",
			Enabled:        true,
			BaseURL:        upstream.URL + "/v1",
			AuthStyle:      config.AuthNone,
			ExposeMode:     config.ExposePool,
			Models:         []string{"deepseek-chat"},
			MaxConcurrency: 2,
		},
		{
			ID:             "opencode-default",
			Name:           "default",
			Kind:           config.KindACP,
			Backend:        "opencode",
			Enabled:        true,
			CustomCommand:  []string{os.Args[0]},
			CustomEnv:      map[string]string{"APX_TEST_FAKE_HARNESS": "1"},
			Models:         []string{"opencode-go/kimi-k3"},
			MaxConcurrency: 2,
		},
	}
	cfg.Normalize()

	reg, _ := descriptors.LoadRegistry(dir)
	sec := secrets.NewFileOnly(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	defer func() { _ = gw.Usage().Close() }()
	defer gw.ACP().Close()
	defer func() {
		if u := gw.Usage(); u != nil {
			_ = u.Close()
		}
	}()

	srv := New(gw)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx, inR, outW)
	}()

	send := func(msg map[string]any) {
		b, _ := json.Marshal(msg)
		_, _ = inW.Write(append(b, '\n'))
	}
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	waitResult := func(id int) (json.RawMessage, string) {
		var text strings.Builder
		for sc.Scan() {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
				Error  *rpcErr         `json:"error"`
			}
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			if m.Method == "session/update" {
				var p struct {
					Update struct {
						SessionUpdate string `json:"sessionUpdate"`
						Content       struct {
							Text string `json:"text"`
						} `json:"content"`
					} `json:"update"`
				}
				if json.Unmarshal(m.Params, &p) == nil && p.Update.SessionUpdate == "agent_message_chunk" {
					text.WriteString(p.Update.Content.Text)
				}
			}
			if string(m.ID) == fmt.Sprintf("%d", id) {
				if m.Error != nil {
					t.Fatalf("RPC %d error: %+v", id, m.Error)
				}
				return m.Result, text.String()
			}
		}
		t.Fatalf("EOF waiting for RPC %d", id)
		return nil, ""
	}

	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	waitResult(1)

	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": dir}})
	res2, _ := waitResult(2)
	var newOut struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(res2, &newOut)

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/set_model",
		"params":  map[string]any{"sessionId": newOut.SessionID, "modelId": "deepseek/deepseek-chat"},
	})
	waitResult(3)

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": newOut.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "say hi"}},
		},
	})
	_, reply := waitResult(4)

	want := "via-harness(apx/deepseek/deepseek-chat): hello from upstream deepseek"
	if reply != want {
		t.Fatalf("reply = %q, want %q", reply, want)
	}

	// Verify synced opencode.json lives in an isolated per-Server dir and contains only the api_key model (no ACP recursion).
	instancesDir := filepath.Join(dir, "profiles", "opencode", "default", "instances")
	matches, globErr := filepath.Glob(filepath.Join(instancesDir, "run-*", ".config", "opencode", "opencode.json"))
	if globErr != nil || len(matches) != 1 {
		t.Fatalf("expected 1 isolated opencode.json under %s, got %v (err=%v)", instancesDir, matches, globErr)
	}
	raw, readErr := os.ReadFile(matches[0])
	if readErr != nil {
		t.Fatalf("read synced opencode.json: %v", readErr)
	}
	if strings.Contains(string(raw), "kimi-k3") {
		t.Fatalf("expected ACP model kimi-k3 to be excluded from synced opencode.json, got: %s", string(raw))
	}
	if !strings.Contains(string(raw), "deepseek/deepseek-chat") {
		t.Fatalf("expected deepseek/deepseek-chat in synced opencode.json, got: %s", string(raw))
	}
	sharedPath := filepath.Join(dir, "profiles", "opencode", "default", ".config", "opencode", "opencode.json")
	if _, err := os.Stat(sharedPath); !os.IsNotExist(err) {
		t.Fatalf("expected shared %s not to be written, stat err=%v", sharedPath, err)
	}

	_ = inW.Close()
	<-serveDone
}

func TestAPIKeyHarnessFallbackToBuiltin(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessPi
	cfg.ACP.APIKeyHarnessMode = config.APIKeyHarnessModeCustom
	cfg.ACP.APIKeyHarnessCommand = filepath.Join(dir, "nonexistent-harness-bin")
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "ds",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "deepseek",
			Enabled: true,
			Models:  []string{"deepseek-chat"},
		},
	}
	cfg.Normalize()

	reg, _ := descriptors.LoadRegistry(dir)
	sec := secrets.NewFileOnly(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	defer func() { _ = gw.Usage().Close() }()
	defer gw.ACP().Close()
	defer func() {
		if u := gw.Usage(); u != nil {
			_ = u.Close()
		}
	}()

	srv := New(gw)
	if _, _, ok := srv.resolveAPIKeyHarness("deepseek/deepseek-chat", ""); ok {
		t.Fatalf("expected missing custom harness binary to fall back to built-in loop")
	}

	// Explicit per-account builtin override also disables harness delegation.
	cfg.Accounts[0].ACPHarness = config.APIKeyHarnessBuiltin
	gw.ApplyLoadedConfig(cfg)
	if _, _, ok := srv.resolveAPIKeyHarness("deepseek/deepseek-chat", ""); ok {
		t.Fatalf("expected per-account builtin override to disable harness delegation")
	}
}

func TestAPIKeyManagedHarnessValidProfileName(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	binName := "pi-acp"
	if runtime.GOOS == "windows" {
		binName = "pi-acp.cmd"
	}
	if err := os.WriteFile(filepath.Join(binDir, binName), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cfg := config.Default()
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessPi
	cfg.ACP.APIKeyHarnessMode = config.APIKeyHarnessModeManaged
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "ds",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "deepseek",
			Enabled: true,
			Models:  []string{"deepseek-chat"},
		},
	}
	cfg.Normalize()

	reg, _ := descriptors.LoadRegistry(dir)
	sec := secrets.NewFileOnly(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() {
		_ = gw.Usage().Close()
		gw.ACP().Close()
		if u := gw.Usage(); u != nil {
			_ = u.Close()
		}
	})

	srv := New(gw)
	t.Cleanup(srv.closeLoopback)

	acct, model, ok := srv.resolveAPIKeyHarness("deepseek/deepseek-chat", "")
	if !ok {
		t.Fatalf("expected managed pi harness to resolve, got fallback to built-in loop")
	}
	if err := config.ValidateName(acct.Name); err != nil {
		t.Fatalf("managed harness account name %q is invalid: %v", acct.Name, err)
	}
	if model != "apx/deepseek/deepseek-chat" {
		t.Fatalf("harness model = %q, want apx/deepseek/deepseek-chat", model)
	}
	piDir := acct.CustomEnv["PI_CODING_AGENT_DIR"]
	if piDir == "" {
		t.Fatalf("expected PI_CODING_AGENT_DIR to be set for isolated managed pi harness")
	}
	modelsPath := filepath.Join(piDir, "models.json")
	raw, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatalf("read synced managed pi models.json: %v", err)
	}
	if !strings.Contains(string(raw), "deepseek/deepseek-chat") {
		t.Fatalf("expected deepseek/deepseek-chat in %s, got: %s", modelsPath, raw)
	}
}

func TestAPIKeyManagedHarnessIsolatesConcurrentServers(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	binName := "pi-acp"
	if runtime.GOOS == "windows" {
		binName = "pi-acp.cmd"
	}
	if err := os.WriteFile(filepath.Join(binDir, binName), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	newTestGW := func() *gateway.Server {
		cfg := config.Default()
		cfg.ACP.APIKeyHarness = config.APIKeyHarnessPi
		cfg.ACP.APIKeyHarnessMode = config.APIKeyHarnessModeManaged
		cfg.Accounts = []config.AccountConfig{
			{
				ID:      "ds",
				Name:    "main",
				Kind:    config.KindAPIKey,
				Backend: "deepseek",
				Enabled: true,
				Models:  []string{"deepseek-chat"},
			},
		}
		cfg.Normalize()
		reg, _ := descriptors.LoadRegistry(dir)
		sec := secrets.NewFileOnly(dir)
		gw := gateway.New(dir, cfg, sec, reg, nil)
		t.Cleanup(func() {
			_ = gw.Usage().Close()
			gw.ACP().Close()
		})
		return gw
	}

	readBaseURL := func(modelsPath string) string {
		t.Helper()
		raw, err := os.ReadFile(modelsPath)
		if err != nil {
			t.Fatalf("read %s: %v", modelsPath, err)
		}
		var doc struct {
			Providers map[string]struct {
				BaseURL string `json:"baseUrl"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", modelsPath, err)
		}
		return doc.Providers["apx"].BaseURL
	}

	srv1 := New(newTestGW())
	srv2 := New(newTestGW())
	t.Cleanup(srv1.closeLoopback)
	t.Cleanup(srv2.closeLoopback)

	acct1, _, ok1 := srv1.resolveAPIKeyHarness("deepseek/deepseek-chat", "")
	acct2, _, ok2 := srv2.resolveAPIKeyHarness("deepseek/deepseek-chat", "")
	if !ok1 || !ok2 {
		t.Fatalf("expected both managed pi harnesses to resolve (ok1=%v, ok2=%v)", ok1, ok2)
	}

	dir1 := acct1.CustomEnv["PI_CODING_AGENT_DIR"]
	dir2 := acct2.CustomEnv["PI_CODING_AGENT_DIR"]
	if dir1 == "" || dir2 == "" {
		t.Fatalf("expected PI_CODING_AGENT_DIR on both accounts (dir1=%q, dir2=%q)", dir1, dir2)
	}
	if dir1 == dir2 {
		t.Fatalf("expected distinct PI_CODING_AGENT_DIR per server, both got %q", dir1)
	}

	url1 := readBaseURL(filepath.Join(dir1, "models.json"))
	url2 := readBaseURL(filepath.Join(dir2, "models.json"))
	if url1 == "" || url2 == "" {
		t.Fatalf("expected non-empty baseUrls (url1=%q, url2=%q)", url1, url2)
	}
	if url1 == url2 {
		t.Fatalf("expected distinct loopback baseUrls per server, both got %q", url1)
	}

	sharedPath := filepath.Join(dir, "profiles", "pi", managedHarnessName, "models.json")
	if _, err := os.Stat(sharedPath); !os.IsNotExist(err) {
		t.Fatalf("expected shared %s not to be written, stat err=%v", sharedPath, err)
	}

	// Closing server 1 cleans up only its own instance dir and does not break server 2.
	srv1.closeLoopback()
	if _, err := os.Stat(dir1); !os.IsNotExist(err) {
		t.Fatalf("expected closed server dir %s to be removed, stat err=%v", dir1, err)
	}
	if got := readBaseURL(filepath.Join(dir2, "models.json")); got != url2 {
		t.Fatalf("server 2 baseUrl changed after server 1 closed: got %q, want %q", got, url2)
	}
}

func TestAPIKeyExistingHarnessIsolatesConcurrentServers(t *testing.T) {
	dir := t.TempDir()

	newTestGW := func() *gateway.Server {
		cfg := config.Default()
		cfg.ACP.APIKeyHarnessAccount = "opencode-default"
		cfg.Accounts = []config.AccountConfig{
			{
				ID:      "ds",
				Name:    "main",
				Kind:    config.KindAPIKey,
				Backend: "deepseek",
				Enabled: true,
				Models:  []string{"deepseek-chat"},
			},
			{
				ID:             "opencode-default",
				Name:           "default",
				Kind:           config.KindACP,
				Backend:        "opencode",
				Enabled:        true,
				CustomCommand:  []string{os.Args[0]},
				CustomEnv:      map[string]string{"APX_TEST_FAKE_HARNESS": "1"},
				MaxConcurrency: 2,
			},
		}
		cfg.Normalize()
		reg, _ := descriptors.LoadRegistry(dir)
		sec := secrets.NewFileOnly(dir)
		gw := gateway.New(dir, cfg, sec, reg, nil)
		t.Cleanup(func() {
			_ = gw.Usage().Close()
			gw.ACP().Close()
		})
		return gw
	}

	readBaseURL := func(xdg string) string {
		t.Helper()
		p := filepath.Join(xdg, "opencode", "opencode.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var doc struct {
			Provider map[string]struct {
				Options struct {
					BaseURL string `json:"baseURL"`
				} `json:"options"`
			} `json:"provider"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		return doc.Provider["apx"].Options.BaseURL
	}

	srv1 := New(newTestGW())
	srv2 := New(newTestGW())
	t.Cleanup(srv1.closeLoopback)
	t.Cleanup(srv2.closeLoopback)

	acct1, _, ok1 := srv1.resolveAPIKeyHarness("deepseek/deepseek-chat", "")
	acct2, _, ok2 := srv2.resolveAPIKeyHarness("deepseek/deepseek-chat", "")
	if !ok1 || !ok2 {
		t.Fatalf("expected both existing opencode harnesses to resolve (ok1=%v, ok2=%v)", ok1, ok2)
	}

	xdg1 := acct1.CustomEnv["XDG_CONFIG_HOME"]
	xdg2 := acct2.CustomEnv["XDG_CONFIG_HOME"]
	if xdg1 == "" || xdg2 == "" {
		t.Fatalf("expected XDG_CONFIG_HOME on both accounts (xdg1=%q, xdg2=%q)", xdg1, xdg2)
	}
	if xdg1 == xdg2 {
		t.Fatalf("expected distinct XDG_CONFIG_HOME per server, both got %q", xdg1)
	}
	url1 := readBaseURL(xdg1)
	url2 := readBaseURL(xdg2)
	if url1 == "" || url2 == "" || url1 == url2 {
		t.Fatalf("expected distinct non-empty loopback baseURLs, got url1=%q url2=%q", url1, url2)
	}
	sharedPath := filepath.Join(dir, "profiles", "opencode", "default", ".config", "opencode", "opencode.json")
	if _, err := os.Stat(sharedPath); !os.IsNotExist(err) {
		t.Fatalf("expected shared %s not to be written, stat err=%v", sharedPath, err)
	}
}

func TestPiHarnessSessionsPersistAcrossClose(t *testing.T) {
	profileDir := filepath.Join(t.TempDir(), "profiles", "pi", managedHarnessName)
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}

	srv := &Server{}
	instanceDir, err := srv.ensureHarnessInstanceDir(config.APIKeyHarnessPi, profileDir)
	if err != nil {
		t.Fatalf("ensure Pi harness instance dir: %v", err)
	}

	sharedSessions := filepath.Join(profileDir, "sessions")
	info, err := os.Stat(sharedSessions)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected persistent shared sessions dir %s, info=%v err=%v", sharedSessions, info, err)
	}

	sessionPath := filepath.Join(instanceDir, "sessions", "persisted.json")
	if err := os.WriteFile(sessionPath, []byte(`{"id":"persisted"}`), 0o600); err != nil {
		t.Fatalf("write session through isolated Pi dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sharedSessions, "persisted.json")); err != nil {
		t.Fatalf("expected session file in shared profile sessions dir: %v", err)
	}

	srv.closeLoopback()
	if _, err := os.Stat(instanceDir); !os.IsNotExist(err) {
		t.Fatalf("expected instance dir %s removed on close, stat err=%v", instanceDir, err)
	}
	if _, err := os.Stat(filepath.Join(sharedSessions, "persisted.json")); err != nil {
		t.Fatalf("session file lost after server close: %v", err)
	}
}

func TestLinkPiProfileEntriesReportsReadError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-profile")
	if err := linkPiProfileEntries(missing, t.TempDir()); err == nil {
		t.Fatal("expected missing shared Pi profile to return an error")
	}
}

func TestIsolatedHarnessPreservesCustomProviderConfig(t *testing.T) {
	cases := []struct {
		name         string
		harness      string
		sharedConfig string
		customMarker string
	}{
		{
			name:         "pi",
			harness:      config.APIKeyHarnessPi,
			sharedConfig: `{"providers":{"custom":{"baseUrl":"https://custom.example/v1","apiKey":"custom-key"}}}`,
			customMarker: `"custom"`,
		},
		{
			name:         "opencode",
			harness:      config.APIKeyHarnessOpenCode,
			sharedConfig: `{"theme":"dark","provider":{"anthropic":{"name":"Anthropic"}}}`,
			customMarker: `"anthropic"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := config.Default()
			cfg.Accounts = []config.AccountConfig{
				{
					ID:      "ds",
					Name:    "main",
					Kind:    config.KindAPIKey,
					Backend: "deepseek",
					Enabled: true,
					Models:  []string{"deepseek-chat"},
				},
			}
			cfg.Normalize()

			reg, _ := descriptors.LoadRegistry(dir)
			sec := secrets.NewFileOnly(dir)
			gw := gateway.New(dir, cfg, sec, reg, nil)
			t.Cleanup(func() {
				_ = gw.Usage().Close()
				gw.ACP().Close()
			})
			srv := New(gw)
			t.Cleanup(srv.closeLoopback)

			profileDir, err := config.EnsureProfileDir(dir, tc.harness, "default")
			if err != nil {
				t.Fatalf("ensure profile dir: %v", err)
			}
			sharedPath := connect.HarnessManagedConfigPath(tc.harness, profileDir)
			if err := os.MkdirAll(filepath.Dir(sharedPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sharedPath, []byte(tc.sharedConfig), 0o600); err != nil {
				t.Fatal(err)
			}

			acct := config.AccountConfig{
				ID:      "existing-" + tc.harness,
				Name:    "default",
				Kind:    config.KindACP,
				Backend: tc.harness,
				Enabled: true,
			}
			got, err := srv.syncIsolatedHarness(cfg, acct, profileDir, "http://127.0.0.1:12345")
			if err != nil {
				t.Fatalf("sync isolated harness: %v", err)
			}

			var instanceConfig string
			switch tc.harness {
			case config.APIKeyHarnessPi:
				instanceConfig = filepath.Join(got.CustomEnv["PI_CODING_AGENT_DIR"], "models.json")
			case config.APIKeyHarnessOpenCode:
				instanceConfig = filepath.Join(got.CustomEnv["XDG_CONFIG_HOME"], "opencode", "opencode.json")
			}
			raw, err := os.ReadFile(instanceConfig)
			if err != nil {
				t.Fatalf("read instance config %s: %v", instanceConfig, err)
			}
			if !strings.Contains(string(raw), tc.customMarker) {
				t.Fatalf("custom provider %s lost from instance config: %s", tc.customMarker, raw)
			}
			if !strings.Contains(string(raw), `"apx"`) {
				t.Fatalf("apx provider missing from instance config: %s", raw)
			}
			sharedAfter, err := os.ReadFile(sharedPath)
			if err != nil {
				t.Fatalf("read shared config: %v", err)
			}
			if string(sharedAfter) != tc.sharedConfig {
				t.Fatalf("shared config was modified: got %s, want %s", sharedAfter, tc.sharedConfig)
			}
		})
	}
}

func TestStaleHarnessInstanceCleanupSkipsLivePID(t *testing.T) {
	profileDir := filepath.Join(t.TempDir(), "profile")
	root := filepath.Join(profileDir, harnessInstancesDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	staleDir := filepath.Join(root, "run-stale")
	liveDir := filepath.Join(root, "run-live")
	unownedDir := filepath.Join(root, "run-unowned")
	for _, d := range []string{staleDir, liveDir, unownedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeHarnessInstanceOwner(staleDir, 999999999); err != nil {
		t.Fatal(err)
	}
	if err := writeHarnessInstanceOwner(liveDir, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "opencode.json"), []byte(`{"apiKey":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "opencode.json"), []byte(`{"apiKey":"live"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := &Server{}
	t.Cleanup(srv.closeLoopback)
	instanceDir, err := srv.ensureHarnessInstanceDir(config.APIKeyHarnessOpenCode, profileDir)
	if err != nil {
		t.Fatalf("ensure OpenCode harness instance dir: %v", err)
	}

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale instance dir %s removed, stat err=%v", staleDir, err)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Fatalf("expected live instance dir %s preserved: %v", liveDir, err)
	}
	if _, err := os.Stat(unownedDir); err != nil {
		t.Fatalf("expected unowned instance dir %s preserved: %v", unownedDir, err)
	}
	if _, err := os.Stat(instanceDir); err != nil {
		t.Fatalf("expected new instance dir %s to exist: %v", instanceDir, err)
	}
}
