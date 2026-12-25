package quota

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestParseVercelCredits(t *testing.T) {
	q, err := ParseVercelCredits([]byte(`{"balance":"95.50","total_used":"4.50"}`))
	if err != nil {
		t.Fatal(err)
	}
	if q.Source != "vercel-live" || q.PlanType != "token-pass" {
		t.Errorf("meta = %+v", q)
	}
	if want := []Balance{{Currency: "USD", Amount: 95.5}}; !slices.Equal(q.Balances, want) {
		t.Errorf("balances = %+v, want %+v", q.Balances, want)
	}
	if q.Credits != "bal: $95.50 · used: $4.50" {
		t.Errorf("credits = %q", q.Credits)
	}

	qNum, err := ParseVercelCredits([]byte(`{"balance":12.25,"total_used":0.75}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []Balance{{Currency: "USD", Amount: 12.25}}; !slices.Equal(qNum.Balances, want) {
		t.Errorf("numeric balances = %+v, want %+v", qNum.Balances, want)
	}
}

func TestFetchVercelQuota(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/credits" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer vck_standard":
			_, _ = io.WriteString(w, `{"balance":"10.00","total_used":"2.50"}`)
		case "Bearer vck_scoped":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"message":"Forbidden","type":"access_denied"}}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	acct := config.AccountConfig{
		ID:      "vercel-token-pass-main",
		Name:    "main",
		Kind:    config.KindAPIKey,
		Backend: "vercel-token-pass",
		BaseURL: srv.URL + "/v1",
	}

	q, err := fetchVercelQuota(context.Background(), acct, "vck_standard")
	if err != nil || q.Source != "vercel-live" || len(q.Balances) != 1 || q.Balances[0].Amount != 10 {
		t.Fatalf("standard key: q=%+v err=%v", q, err)
	}

	q, err = fetchVercelQuota(context.Background(), acct, "vck_scoped")
	if err != nil || q.Source != "local-tracked" || q.PlanType != "token-pass" {
		t.Fatalf("scoped key 403: q=%+v err=%v, want local-tracked with nil error", q, err)
	}

	if _, err := fetchVercelQuota(context.Background(), acct, "vck_bad"); err == nil {
		t.Fatalf("bad key: expected error, got nil")
	}
}
