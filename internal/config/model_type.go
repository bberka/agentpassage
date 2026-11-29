package config

import "strings"

// ModelTypeImage marks a model that makes images and can't chat. Chat models
// carry no type.
const ModelTypeImage = "image"

// IsImageModel reports whether a model makes images instead of chatting. It is
// the only place that decides this: the model lists, routing, the chat error
// and the generate_image tool all ask it.
//
// Every model of a ComfyUI account is an image model. On other backends it goes
// by the names the image-only model families use, with any "<vendor>/" prefix
// ignored.
func IsImageModel(backend, model string) bool {
	if strings.EqualFold(strings.TrimSpace(backend), "comfyui") {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	for _, prefix := range []string{"dall-e-", "gpt-image-", "imagen-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
