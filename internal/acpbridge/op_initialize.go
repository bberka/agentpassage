package acpbridge

import (
	"encoding/json"

	"github.com/bberka/agentpassage/internal/gateway"
)

func (b *bridgeServer) handleInitialize(msg rpcMsg) {
	var initP struct {
		ClientCapabilities struct {
			FS struct {
				ReadTextFile  bool `json:"readTextFile"`
				WriteTextFile bool `json:"writeTextFile"`
			} `json:"fs"`
			Terminal bool `json:"terminal"`
		} `json:"clientCapabilities"`
	}
	_ = json.Unmarshal(msg.Params, &initP)
	b.caps = clientCaps{
		ReadTextFile:  initP.ClientCapabilities.FS.ReadTextFile,
		WriteTextFile: initP.ClientCapabilities.FS.WriteTextFile,
		Terminal:      initP.ClientCapabilities.Terminal,
	}
	b.replyOK(msg.ID, map[string]any{
		"protocolVersion": 1,
		"agentInfo": map[string]string{
			"name":    "apx ACP Gateway",
			"version": gateway.Version,
		},
		"agentCapabilities": map[string]any{
			"loadSession": true,
			"mcpCapabilities": map[string]any{
				"http": true,
				"sse":  true,
			},
			"sessionCapabilities": map[string]any{
				"load":   map[string]any{},
				"list":   map[string]any{},
				"fork":   map[string]any{},
				"resume": map[string]any{},
			},
			"promptCapabilities": map[string]any{
				"image":           true,
				"audio":           true,
				"embeddedContext": true,
			},
		},
		"authMethods": []any{},
	})
}
