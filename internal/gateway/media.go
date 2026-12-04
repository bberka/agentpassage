package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend/httpbackend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/privacy"
	"github.com/bberka/agentpassage/internal/router"
)

// ImageRequest is the OpenAI-compatible payload for image generation shared by
// POST /v1/images/generations and the built-in MCP server.
type ImageRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	Size           string `json:"size,omitempty"`
	NegativePrompt string `json:"negative_prompt,omitempty"`
	Seed           *int64 `json:"seed,omitempty"`
	N              int    `json:"n,omitempty"`
}

var (
	// ErrUnknownImageModel is returned when the requested model does not resolve.
	ErrUnknownImageModel = errors.New("unknown model")
	// ErrNotImageModel is returned when the requested model is a chat model rather than an image model.
	ErrNotImageModel = errors.New("model is not an image model")
)

type mediaResult struct {
	StatusCode  int
	ContentType string
	Body        []byte
	Account     string
	PrivSess    *privacy.Session
}

// handleOpenAIImages proxies OpenAI-compatible image generation (`POST /v1/images/generations`)
// through the router, pool, and HTTP API-key backend (OpenAI, OpenRouter, local Comfy/LM Studio, etc.).
func (s *Server) handleOpenAIImages(w http.ResponseWriter, r *http.Request) {
	s.proxyMediaJSON(w, r, "/images/generations")
}

// handleOpenAIAudioSpeech proxies OpenAI-compatible TTS (`POST /v1/audio/speech`)
// returning raw audio bytes (mp3/wav/opus/etc.) directly to the client.
func (s *Server) handleOpenAIAudioSpeech(w http.ResponseWriter, r *http.Request) {
	s.proxyMediaJSON(w, r, "/audio/speech")
}

// handleOpenAIAudioTranscriptions proxies OpenAI-compatible STT (`POST /v1/audio/transcriptions`),
// preserving multipart/form-data uploads (audio file + model field).
func (s *Server) handleOpenAIAudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	body, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "failed to read multipart body")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	_ = r.ParseMultipartForm(32 << 20)
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "model form field is required")
		return
	}
	s.proxyMediaRaw(w, r, "/audio/transcriptions", model, body, r.Header.Get("Content-Type"), start)
}

// mediaTimeout allows images far longer: a local model has to load first and
// may be working through a queue.
func mediaTimeout(upstreamSuffix string) time.Duration {
	if upstreamSuffix == "/images/generations" {
		return 15 * time.Minute
	}
	return 2 * time.Minute
}

func (s *Server) proxyMediaJSON(w http.ResponseWriter, r *http.Request, upstreamSuffix string) {
	start := time.Now()
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "failed to read request body")
		return
	}
	var meta struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &meta); err != nil || strings.TrimSpace(meta.Model) == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	s.proxyMediaRaw(w, r, upstreamSuffix, strings.TrimSpace(meta.Model), body, "application/json", start)
}

func (s *Server) proxyMediaRaw(w http.ResponseWriter, r *http.Request, upstreamSuffix, model string, body []byte, contentType string, start time.Time) {
	principal := principalFromContext(r.Context())
	if principal != nil && principal.Client != nil && !principal.Client.AllowsModel(model) {
		writeOpenAIError(w, http.StatusForbidden, "model_not_allowed", fmt.Sprintf("API key %q is not permitted to use model %q", principal.Client.Name, model))
		return
	}
	project := projectFromRequest(r)
	plan, err := s.router.ResolveForProject(model, project)
	if err != nil {
		writeOpenAIError(w, http.StatusNotFound, "model_not_found", err.Error())
		return
	}

	if accessErr := s.agentAccessError(principal, plan); accessErr != nil {
		writeOpenAIError(w, http.StatusForbidden, "model_not_allowed", accessErr.Error())
		return
	}

	res, lastAcct, err := s.executeMedia(r.Context(), plan, upstreamSuffix, model, body, contentType)
	if err == nil {
		if res.ContentType != "" {
			w.Header().Set("Content-Type", res.ContentType)
		}
		w.Header().Set("X-Apx-Account", res.Account)
		s.recordPrivacyHeader(w, res.PrivSess, model)
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(res.Body)
		upstream := plan.UpstreamModel
		if upstream == "" {
			upstream = model
		}
		s.recordMediaUsage(r, upstream, res.Account, plan.Backend, res.StatusCode, start)
		if s.logs != nil {
			s.logs.Add(logbuf.Entry{
				Level:         logbuf.LevelInfo,
				Kind:          "request",
				Method:        r.Method,
				Path:          r.URL.Path,
				Model:         model,
				UpstreamModel: plan.UpstreamModel,
				Project:       project,
				Account:       res.Account,
				Status:        res.StatusCode,
				DurationMs:    time.Since(start).Milliseconds(),
			})
		}
		return
	}

	var status int
	var errType string
	if errors.Is(err, errInvalidMediaBody) {
		status = http.StatusBadRequest
		errType = "invalid_request_error"
	} else {
		status = httpStatusFromError(err)
		errType = "api_error"
	}
	if s.logs != nil {
		s.logs.Add(logbuf.Entry{
			Level:      logbuf.LevelError,
			Kind:       "request",
			Method:     r.Method,
			Path:       r.URL.Path,
			Model:      model,
			Project:    project,
			Account:    lastAcct,
			Status:     status,
			DurationMs: time.Since(start).Milliseconds(),
			Error:      fmt.Sprint(err),
		})
	}
	writeOpenAIError(w, status, errType, fmt.Sprint(err))
}

var errInvalidMediaBody = errors.New("invalid request body")

// GenerateImage executes an image generation request through the same routing,
// pool, privacy, and HTTP upstream path as POST /v1/images/generations.
func (s *Server) GenerateImage(ctx context.Context, req ImageRequest) ([]byte, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return nil, fmt.Errorf("%w: model is required", ErrUnknownImageModel)
	}
	plan, err := s.router.Resolve(model)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnknownImageModel, err)
	}
	if !plan.IsImage() {
		return nil, fmt.Errorf("%w: %s", ErrNotImageModel, model)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	res, _, err := s.executeMedia(ctx, plan, "/images/generations", model, body, "application/json")
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

func (s *Server) executeMedia(ctx context.Context, plan *router.Plan, upstreamSuffix, model string, body []byte, contentType string) (*mediaResult, string, error) {
	// Rewrite `model` in JSON payloads to the upstream model ID (strip `<backend>/` prefix).
	sendBody := body
	if strings.Contains(strings.ToLower(contentType), "application/json") && plan.UpstreamModel != "" && plan.UpstreamModel != model {
		var obj map[string]any
		if json.Unmarshal(body, &obj) == nil {
			obj["model"] = plan.UpstreamModel
			if rewritten, err := json.Marshal(obj); err == nil {
				sendBody = rewritten
			}
		}
	}

	privSess := s.newPrivacySession()
	var err error
	sendBody, err = privSess.RedactPassthrough(contentType, sendBody)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", errInvalidMediaBody, err)
	}

	tried := make(map[string]bool)
	var lastErr error
	var lastAcct string
	client := &http.Client{Timeout: mediaTimeout(upstreamSuffix)}

	for attempt := 0; attempt < max(len(plan.CandidateIDs), 1); attempt++ {
		lease, err := s.pool.Acquire(s.buildPoolSelectRequest(ctx, plan, "", tried))
		if err != nil {
			if lastErr == nil {
				lastErr = err
			}
			break
		}
		acct := lease.Account
		lastAcct = acct.Backend + "/" + acct.Name
		tried[acct.ID] = true

		if acct.Kind != config.KindAPIKey || strings.TrimSpace(acct.BaseURL) == "" {
			lease.Release()
			lastErr = fmt.Errorf("account %s does not support HTTP media endpoint %s", lastAcct, upstreamSuffix)
			continue
		}

		apiKey, _ := s.secrets.Get(acct.ID)
		post := func() (*http.Response, error) {
			upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(acct.BaseURL, "/")+upstreamSuffix, bytes.NewReader(sendBody))
			if err != nil {
				return nil, err
			}
			if contentType != "" {
				upReq.Header.Set("Content-Type", contentType)
			}
			if apiKey != "" && acct.AuthStyle != config.AuthNone {
				upReq.Header.Set("Authorization", "Bearer "+apiKey)
			}
			return client.Do(upReq)
		}

		endAct := s.beginLimitActivity(acct.ID, plan.UpstreamModel)
		resp, err := post()
		if err != nil {
			// A stopped local server with a start command is started, then asked again.
			retry, startErr := s.httpBE.StartIfDown(ctx, acct, apiKey, err)
			if retry {
				resp, err = post()
			} else if startErr != nil {
				endAct()
				lease.Release()
				lastErr = startErr
				continue
			}
		}
		endAct()
		lease.Release()
		if err != nil {
			lastErr = err
			if down := httpbackend.Unreachable(acct, err); down != nil {
				lastErr = down
			}
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		_ = resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			s.pool.RecordSuccess(acct.ID)
			return &mediaResult{
				StatusCode:  resp.StatusCode,
				ContentType: resp.Header.Get("Content-Type"),
				Body:        privSess.RestorePassthrough(respBody),
				Account:     lastAcct,
				PrivSess:    privSess,
			}, lastAcct, nil
		}
		lastErr = fmt.Errorf("upstream %s HTTP %d: %s", lastAcct, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	return nil, lastAcct, lastErr
}
