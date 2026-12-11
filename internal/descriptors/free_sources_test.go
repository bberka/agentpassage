package descriptors

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// emptyPath points PATH at an empty temp dir so no real agent binary is found.
func emptyPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	return dir
}

func findFree(t *testing.T, rows []FreeSourceStatus, id string) FreeSourceStatus {
	t.Helper()
	for _, r := range rows {
		if r.Source.ID == id {
			return r
		}
	}
	t.Fatalf("free source %q missing from list", id)
	return FreeSourceStatus{}
}

// Every catalog entry must name a preset or agent this build knows, so none is silently dropped.
func TestFreeSourcesRefsResolve(t *testing.T) {
	emptyPath(t)
	reg, _ := LoadRegistry(t.TempDir())
	rows := FreeSources(reg, nil)
	if len(rows) != len(freeSources) {
		t.Fatalf("listed %d of %d sources; a Ref does not resolve", len(rows), len(freeSources))
	}
	for _, s := range freeSources {
		if s.URL == "" || s.Catch == "" {
			t.Errorf("%s needs a URL and a catch", s.ID)
		}
	}
}

// Z.AI and Cohere bar a gateway in their terms, and Qwen Code has no free quota
// left (issue #108, checked 2026-12-11). None may appear as a free source.
func TestBarredAndPaidProvidersAreNotFreeSources(t *testing.T) {
	left := map[string]string{
		"zai":       "its terms bar third-party clients",
		"cohere":    "its terms bar sharing an account",
		"qwen-code": "it has no free quota left",
	}
	for _, s := range freeSources {
		if why, ok := left[s.Ref]; ok {
			t.Errorf("free source %q lists %s, but %s", s.ID, s.Ref, why)
		}
	}
	for _, id := range []string{"zai", "cohere"} {
		for _, p := range BuiltInPresets() {
			if p.ID == id {
				t.Errorf("preset %q exists, but %s", id, left[id])
			}
		}
	}
}

func TestFreeSourceAPIStateFollowsAccounts(t *testing.T) {
	emptyPath(t)
	reg, _ := LoadRegistry(t.TempDir())

	none := FreeSources(reg, nil)
	if got := findFree(t, none, "opencode-go").State; got != FreeStateNeedsKey {
		t.Fatalf("opencode-go without an account: state %q, want %q", got, FreeStateNeedsKey)
	}
	if r := findFree(t, none, "opencode-go"); r.Preset == nil || r.Preset.ID != "opencode-go" {
		t.Fatalf("API row should carry the preset the add flow opens")
	}

	withGo := FreeSources(reg, []config.AccountConfig{{Kind: config.KindAPIKey, Backend: "opencode-go"}})
	if got := findFree(t, withGo, "opencode-go").State; got != FreeStateReady {
		t.Fatalf("opencode-go with an account: state %q, want %q", got, FreeStateReady)
	}
	// An ACP account of the same name must not count as a key account.
	wrongKind := FreeSources(reg, []config.AccountConfig{{Kind: config.KindACP, Backend: "opencode-go"}})
	if got := findFree(t, wrongKind, "opencode-go").State; got != FreeStateNeedsKey {
		t.Fatalf("ACP account counted for an API source: state %q", got)
	}
}

// A Go free model whose list says it trains on requests is not ready until the
// workspace allows training endpoints. Other free models stay ready, and paid
// models are not in the free list.
func TestFreeSourceGoListsFreeModelsAndTheirSetting(t *testing.T) {
	emptyPath(t)
	reg, _ := LoadRegistry(t.TempDir())
	accounts := []config.AccountConfig{{
		Kind: config.KindAPIKey, Backend: "opencode-go",
		ModelMeta: map[string]config.ModelMeta{
			"beam-free":               {Free: true},
			"iceman-contributor-free": {Free: true, TrainsOnPrompts: true},
			"kimi-k3":                 {},
		},
	}}
	row := findFree(t, FreeSources(reg, accounts), "opencode-go")
	if row.State != FreeStateReady {
		t.Fatalf("source state = %q, want %q", row.State, FreeStateReady)
	}
	if len(row.Models) != 2 {
		t.Fatalf("free models = %+v, want beam-free and iceman only", row.Models)
	}
	if row.Models[0].ID != "beam-free" || row.Models[0].State != FreeStateReady {
		t.Errorf("first model = %+v, want beam-free ready", row.Models[0])
	}
	ice := row.Models[1]
	if ice.ID != "iceman-contributor-free" || ice.State != FreeStateNeedsSetting || ice.Note != FreeGoTrainingSetting {
		t.Errorf("iceman = %+v, want needs setting with %q", ice, FreeGoTrainingSetting)
	}
}

func TestFreeSourceAgentStateInstallThenSignIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake binary is a shell script")
	}
	dir := emptyPath(t)
	reg, _ := LoadRegistry(t.TempDir())

	// Not installed: apx can install OpenCode from the registry, so the row says so.
	row := findFree(t, FreeSources(reg, nil), "opencode-zen")
	if row.State != FreeStateNeedsInstall || row.Install == nil {
		t.Fatalf("opencode without a binary: state %q install %v, want needs install with a descriptor", row.State, row.Install)
	}

	// Installed, no ACP account: sign in next.
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findFree(t, FreeSources(reg, nil), "opencode-zen").State; got != FreeStateNeedsSignIn {
		t.Fatalf("installed, no account: state %q, want %q", got, FreeStateNeedsSignIn)
	}

	// Installed with an ACP account: ready.
	acct := []config.AccountConfig{{Kind: config.KindACP, Backend: "opencode"}}
	row = findFree(t, FreeSources(reg, acct), "opencode-zen")
	if row.State != FreeStateReady || row.Install != nil {
		t.Fatalf("installed with account: state %q install %v, want ready", row.State, row.Install)
	}
}

// Antigravity CLI is listed as a free source because its plans page gives unpaid
// personal accounts a weekly quota. The row must be an agent source with a
// working ref and no API preset.
func TestFreeSourceAntigravityIsAgentSource(t *testing.T) {
	emptyPath(t)
	reg, _ := LoadRegistry(t.TempDir())
	row := findFree(t, FreeSources(reg, nil), "agy-free")
	if row.Source.Kind != FreeKindAgent || row.Source.Ref != "agy" {
		t.Fatalf("agy-free = kind %q ref %q, want agent/agy", row.Source.Kind, row.Source.Ref)
	}
	if row.Preset != nil {
		t.Errorf("agent source must not carry an API preset")
	}
}
