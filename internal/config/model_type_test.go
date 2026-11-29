package config

import "testing"

func TestIsImageModel(t *testing.T) {
	cases := []struct {
		backend string
		model   string
		want    bool
	}{
		{"comfyui", "sdxl", true},
		{"ComfyUI", "flux-dev.safetensors", true},
		{"openai", "dall-e-3", true},
		{"openai", "dall-e-2", true},
		{"openai", "gpt-image-1", true},
		{"openrouter", "openai/gpt-image-1", true},
		{"google", "imagen-3.0-generate-002", true},
		{"ollama", "sdxl", false},
		{"openai", "dall-e", false},
		{"openai", "gpt-image", false},
		{"openai", "imagenet-classifier", false},
		{"openrouter", "comfyui/chat-model", false},
		{"openai", "gpt-4o", false},
		{"deepseek", "deepseek-chat", false},
		{"agy", "gemini-4-neon", false},
		{"claude", "claude-sonnet-5-5", false},
	}
	for _, tc := range cases {
		got := IsImageModel(tc.backend, tc.model)
		if got != tc.want {
			t.Errorf("IsImageModel(%q, %q) = %v, want %v", tc.backend, tc.model, got, tc.want)
		}
	}
}

func TestIsEmbeddingModel(t *testing.T) {
	cases := []struct {
		backend string
		model   string
		want    bool
	}{
		{"openai", "text-embedding-3-small", true},
		{"openai", "text-embedding-3-large", true},
		{"openrouter", "openai/text-embedding-3-small", true},
		{"cohere", "embed-english-v3.0", true},
		{"cohere", "embedding-english-v3", true},
		{"ollama", "nomic-embed-text", true},
		{"ollama", "bge-m3", true},
		{"ollama", "gte-large", true},
		{"voyage", "voyage-3", true},
		{"openai", "qwen3-embedding-8b", true},
		{"openai", "gpt-4o", false},
		{"openai", "dall-e-3", false},
		{"deepseek", "deepseek-chat", false},
		{"agy", "gemini-4-neon", false},
		{"claude", "claude-sonnet-5-5", false},
		{"openai", "text-embedded-chat", false},
	}
	for _, tc := range cases {
		got := IsEmbeddingModel(tc.backend, tc.model)
		if got != tc.want {
			t.Errorf("IsEmbeddingModel(%q, %q) = %v, want %v", tc.backend, tc.model, got, tc.want)
		}
	}
}

func TestAccountIsEmbeddingModelReadsModelListType(t *testing.T) {
	acct := AccountConfig{
		Backend: "opencode-go",
		ModelMeta: map[string]ModelMeta{
			"go-vector-1": {Embedding: true},
		},
	}
	if !acct.IsEmbeddingModel("go-vector-1") {
		t.Error("a model typed embedding by its provider was not recognized")
	}
	if !acct.IsEmbeddingModel("text-embedding-3-small") {
		t.Error("an embedding name was not recognized")
	}
	if acct.IsEmbeddingModel("kimi-k3") {
		t.Error("a chat model was treated as embedding")
	}
}
