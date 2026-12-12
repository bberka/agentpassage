package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var discordWebhookURL = regexp.MustCompile(`^https://discord\.com/api/webhooks/[0-9]+/[A-Za-z0-9_-]+$`)

func postGatewayStarted(dataDir, version, commit string) error {
	secret, err := os.ReadFile(filepath.Join(dataDir, "discord-status-webhook"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("Discord status: could not read the webhook file")
	}
	webhook := strings.TrimSpace(string(secret))
	if !discordWebhookURL.MatchString(webhook) {
		return errors.New("Discord status: invalid webhook URL in the webhook file")
	}
	content := "**AgentPassage gateway started**\nVersion " + version
	if commit != "" {
		content += " (" + commit + ")"
	}
	payload, err := json.Marshal(map[string]any{
		"content": content,
		"allowed_mentions": map[string]any{
			"parse": []string{},
		},
	})
	if err != nil {
		return errors.New("Discord status: could not encode the message")
	}
	client := &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Post(webhook+"?wait=true", "application/json", bytes.NewReader(payload))
	if err != nil {
		return errors.New("Discord status: could not reach Discord")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Discord status: HTTP %d", resp.StatusCode)
	}
	return nil
}
