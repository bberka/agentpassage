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
