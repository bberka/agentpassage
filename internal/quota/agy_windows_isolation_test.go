package quota

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

func writeAgyToken(t *testing.T, pdir, access string, expiry time.Time) {
	t.Helper()
	dir := filepath.Dir(agyTokenPath(pdir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"token":{"access_token":"` + access + `","expiry":"` + expiry.Format(time.RFC3339Nano) + `"}}`
	if err := os.WriteFile(agyTokenPath(pdir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeAgyQuota serves per-token buckets so two accounts can differ.
func fakeAgyQuota(t *testing.T) {
	t.Helper()
	soon := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	week := time.Now().Add(100 * time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gemini := "1"
		switch r.Header.Get("Authorization") {
		case "Bearer tok-bb":
			gemini = "0.35"
		case "Bearer tok-zdk":
			gemini = "0.9"
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"buckets":[
			{"modelId":"gemini-3-flash","remainingFraction":` + gemini + `,"resetTime":"` + soon + `"},
			{"modelId":"gemini-3-pro","remainingFraction":0.2,"resetTime":"` + week + `"},
			{"modelId":"claude-sonnet-5-5-low","remainingFraction":1,"resetTime":"` + soon + `"},
			{"modelId":"tab_flash_lite_preview","remainingFraction":1}]}`))
	}))
	t.Cleanup(srv.Close)
	old := agyQuotaURL
	agyQuotaURL = srv.URL
	t.Cleanup(func() { agyQuotaURL = old })
	oldOS := agyGOOS
	agyGOOS = "windows"
	t.Cleanup(func() { agyGOOS = oldOS })
}

func TestAgyWindowsQuotaIsPerProfile(t *testing.T) {
	fakeAgyQuota(t)
	dataDir := t.TempDir()
	want := map[string]float64{"bb": 35, "zdk": 90}
	for name, left := range want {
		pdir, err := config.ProfileDir(dataDir, "agy", name)
		if err != nil {
			t.Fatal(err)
		}
		writeAgyToken(t, pdir, "tok-"+name, time.Now().Add(time.Hour))
		q, err := fetchAgyQuota(context.Background(), config.AccountConfig{Backend: "agy", Name: name}, dataDir)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if q.Source != "agy-live" || q.Primary == nil || q.Primary.LeftPercent != left {
			t.Fatalf("%s: source=%q primary=%+v, want %v%% left", name, q.Source, q.Primary, left)
		}
		if q.Secondary == nil || q.Secondary.Label != "Weekly" || q.Secondary.LeftPercent != 20 {
			t.Fatalf("%s: secondary = %+v, want the weekly limit at 20%% left", name, q.Secondary)
		}
		if len(q.Groups) != 2 {
			t.Fatalf("%s: groups = %+v, want Gemini and Claude & GPT", name, q.Groups)
		}
	}
}

func TestAgyWindowsQuotaWithoutOwnLogin(t *testing.T) {
	fakeAgyQuota(t)
	dataDir := t.TempDir()
	acct := config.AccountConfig{Backend: "agy", Name: "none"}
	if _, err := fetchAgyQuota(context.Background(), acct, dataDir); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("err = %v, want not signed in (must not use the host session)", err)
	}

	pdir, _ := config.ProfileDir(dataDir, "agy", "old")
	writeAgyToken(t, pdir, "tok-bb", time.Now().Add(-time.Hour))
	acct.Name = "old"
	if _, err := fetchAgyQuota(context.Background(), acct, dataDir); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("err = %v, want login expired", err)
	}
}
