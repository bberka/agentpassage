package router

import (
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestEmbeddingModelsMarkedAndFiltered(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "opencode-go-main",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "opencode-go",
			Enabled: true,
			Models:  []string{"kimi-k3", "text-embedding-3-small", "go-vector-1"},
			// A provider that types its list can mark a model whose name says nothing.
			ModelMeta: map[string]config.ModelMeta{
				"go-vector-1": {Embedding: true},
			},
		},
	}

	r := New(cfg)
	all := r.ListModels(false)
	byID := make(map[string]ModelEntry, len(all))
	for _, m := range all {
		byID[m.ID] = m
	}

	for _, id := range []string{"opencode-go/text-embedding-3-small", "opencode-go/go-vector-1"} {
		m, ok := byID[id]
		if !ok {
			t.Fatalf("missing %q in ListModels", id)
		}
		if !m.IsEmbedding() || m.ModelType != config.ModelTypeEmbedding {
			t.Errorf("%q: ModelType=%q IsEmbedding=%v, want embedding", id, m.ModelType, m.IsEmbedding())
		}
	}
	if m := byID["opencode-go/kimi-k3"]; m.IsEmbedding() || m.ModelType != "" {
		t.Errorf("chat model: ModelType=%q IsEmbedding=%v, want chat (empty)", m.ModelType, m.IsEmbedding())
	}

	chat := r.ListChatModels(false)
	if len(chat) != 1 || chat[0].ID != "opencode-go/kimi-k3" {
		t.Fatalf("ListChatModels = %+v, want only the chat model", chat)
	}
	emb := r.ListEmbeddingModels(false)
	if len(emb) != 2 {
		t.Fatalf("ListEmbeddingModels = %+v, want 2", emb)
	}

	for _, id := range []string{"opencode-go/text-embedding-3-small", "opencode-go/go-vector-1"} {
		plan, err := r.Resolve(id)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", id, err)
		}
		if !plan.IsEmbedding() {
			t.Errorf("Resolve(%q).IsEmbedding = false, want true", id)
		}
	}
	plan, err := r.Resolve("opencode-go/kimi-k3")
	if err != nil {
		t.Fatal(err)
	}
	if plan.IsEmbedding() {
		t.Error("chat plan reported as embedding")
	}
}
