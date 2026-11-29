package httpbackend

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// llama.cpp lists "capabilities" as an array, which must not fail the list.
func TestLlamaCppModelListIsRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"models":[{"name":"inkling-2-mini","model":"inkling-2-mini","type":"model","capabilities":["completion"]}],
			"object":"list","data":[{"id":"inkling-2-mini","object":"model","owned_by":"llamacpp"}]}`)
	}))
	t.Cleanup(srv.Close)
	acct := config.AccountConfig{ID: "llamacpp-inkling", Backend: "llamacpp", Name: "inkling", Kind: config.KindAPIKey,
		BaseURL: srv.URL + "/v1", AuthStyle: config.AuthNone}

	models, err := New().TestAccount(context.Background(), acct, "")

	if err != nil || !slices.Equal(models, []string{"inkling-2-mini"}) {
		t.Fatalf("models = %v, err = %v", models, err)
	}
}
