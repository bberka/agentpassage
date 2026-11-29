package config

import "strings"

// ModelTypeImage marks a model that makes images and can't chat. Chat models
// carry no type.
const ModelTypeImage = "image"

// ModelTypeEmbedding marks a model that turns text into vectors and can't chat.
const ModelTypeEmbedding = "embedding"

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

// IsEmbeddingModel reports whether a model turns text into vectors instead of
// chatting. It goes by the names the embedding-only families use, with any
// "<vendor>/" prefix ignored. A provider's model list can also mark a model as
// one; AccountConfig.IsEmbeddingModel reads that.
func IsEmbeddingModel(backend, model string) bool {
	name := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	for _, prefix := range []string{"text-embedding-", "embedding-", "embed-", "nomic-embed", "bge-", "gte-", "e5-", "voyage-", "jina-embed", "cohere-embed"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	if strings.Contains(name, "embedding") {
		return true
	}
	return strings.Contains(name, "-embed-") || strings.HasSuffix(name, "-embed")
}

// IsEmbeddingModel reports whether this account's model list says model is an
// embedding model, or its name is one.
func (a AccountConfig) IsEmbeddingModel(model string) bool {
	if IsEmbeddingModel(a.Backend, model) {
		return true
	}
	return a.ModelMeta[model].Embedding
}
