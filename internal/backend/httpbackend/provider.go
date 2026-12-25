package httpbackend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/version"
)

// userAgent is how apx names itself to providers that ask clients to.
const userAgent = "apx/" + version.Number

// identify sets apx's own user agent for a provider that asks for one. Other
// providers keep Go's default, as before.
func identify(req *http.Request, acct config.AccountConfig) {
	if p, ok := descriptors.PresetForBackend(acct.Backend); ok && p.OwnUserAgent {
		req.Header.Set("User-Agent", userAgent)
	}
}

// modelsURL is where the account's model list is: <base>/models unless its
// provider keeps the list elsewhere.
func modelsURL(acct config.AccountConfig) string {
	p, _ := descriptors.PresetForBackend(acct.Backend)
	if u := resolve(acct, p.ModelsURL); u != "" {
		return u
	}
	return trimBaseURL(acct.BaseURL) + "/models"
}

// resolve returns a preset's URL on the account's own host, or "" when ref is
// empty. The preset writes it relative to the base URL.
func resolve(acct config.AccountConfig, ref string) string {
	if ref == "" {
		return ""
	}
	b, err := url.Parse(trimBaseURL(acct.BaseURL) + "/")
	r, err2 := url.Parse(ref)
	if err != nil || err2 != nil {
		return ""
	}
	return b.ResolveReference(r).String()
}

// checkKey asks a provider whose model list is public whether the key is
// valid, so that testing the account means something.
func (c *Client) checkKey(ctx context.Context, acct config.AccountConfig, apiKey string) error {
	p, _ := descriptors.PresetForBackend(acct.Backend)
	target := resolve(acct, p.KeyCheckURL)
	if target == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	applyAuth(req, acct, apiKey)
	identify(req, acct)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return sendError(acct, err)
	}
	defer resp.Body.Close()
	if p.KeyCheckAllow403 && resp.StatusCode == http.StatusForbidden {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr != nil {
			return &backend.BackendError{Kind: backend.ErrKindTransient, Message: readErr.Error(), Cause: readErr}
		}
		if backend.ClassifyHTTPStatus(resp.StatusCode, string(body)) == backend.ErrKindRestricted {
			return makeHTTPError(resp, body)
		}
		return nil
	}
	_, err = readBody(resp, 1<<20)
	return err
}

// sessionHeader returns the session header a chat request to acct carries, or
// an empty name when the provider asks for none or no ID can be made.
//
// A header the client sent is forwarded as it is. Otherwise the ID is a hash,
// so no local ID or prompt text leaves the machine: of the conversation's ID
// when the caller knows it, else of how the conversation opens, which every
// later turn repeats. The account is part of the hash, so two accounts never
// show the provider the same ID.
func sessionHeader(acct config.AccountConfig, req backend.ChatRequest) (name, value string) {
	p, ok := descriptors.PresetForBackend(acct.Backend)
	if !ok || p.SessionHeader == "" {
		return "", ""
	}
	if sent := strings.TrimSpace(req.ProviderSessions[strings.ToLower(p.SessionHeader)]); sent != "" {
		return p.SessionHeader, sent
	}
	parts := []string{"conversation", req.Conversation}
	if req.Conversation == "" {
		system, first := opening(req.Messages)
		if system == "" && first == "" {
			return "", ""
		}
		user := ""
		if req.SharedSession {
			user = req.SessionKey
		}
		parts = []string{"opening", user, system, first}
	}
	h := sha256.New()
	for _, part := range append([]string{acct.ID}, parts...) {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return p.SessionHeader, "apx-" + hex.EncodeToString(h.Sum(nil))[:32]
}

// opening returns the system prompt and the first user message.
func opening(msgs []backend.Message) (system, first string) {
	var sys []string
	for _, m := range msgs {
		switch m.Role {
		case "system":
			sys = append(sys, m.Content)
		case "user":
			if first == "" {
				first = m.Content
			}
		}
	}
	return strings.Join(sys, "\n"), first
}
