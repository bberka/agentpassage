package config

import "strings"

// ModelType values distinguish text/chat models from image generation models.
const (
	ModelTypeChat  = "chat"
	ModelTypeImage = "image"
)

// IsImageModel reports whether the given backend and upstream model ID refer
// to an image-generation model rather than a text/chat model.
func IsImageModel(backend, model string) bool {
	if strings.EqualFold(strings.TrimSpace(backend), "comfyui") {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	switch {
	case name == "dall-e" || strings.HasPrefix(name, "dall-e-"):
		return true
	case strings.HasPrefix(name, "gpt-image-"):
		return true
	case strings.HasPrefix(name, "imagen-"):
		return true
	}
	return false
}

// ModelTypeFor returns ModelTypeImage for image-generation models and
// ModelTypeChat for all other models.
func ModelTypeFor(backend, model string) string {
	if IsImageModel(backend, model) {
		return ModelTypeImage
	}
	return ModelTypeChat
}
