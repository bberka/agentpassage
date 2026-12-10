package gateway

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/bberka/agentpassage/internal/setup"
)

func (s *Server) handleAdminExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isEncryptedExportRequest(r) {
		writeOpenAIError(w, http.StatusForbidden, "insecure_transport", "Setup export requires HTTPS (or a direct loopback / SSH-forwarded connection).")
		return
	}

	var req setup.ExportRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Failed to read export request.")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Invalid export request JSON.")
				return
			}
		}
	}

	bundle := setup.BuildExport(s.Config(), s.secrets, Version, req.IncludeAPIKeys)
	writeJSON(w, http.StatusOK, bundle)
}

// isEncryptedExportRequest reports whether r arrived over TLS, over HTTPS
// terminated by a local loopback proxy (Tailscale Serve, Cloudflare Tunnel,
// Caddy/nginx), or directly from loopback (such as an SSH port forward).
func isEncryptedExportRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil || !ip.IsLoopback() {
		return false
	}

	xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	fwd := strings.TrimSpace(r.Header.Get("Forwarded"))
	xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	cfip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))

	if xfp == "" && fwd == "" && xff == "" && cfip == "" {
		// Direct loopback connection (local or SSH -L port forward).
		return true
	}
	if xfp != "" {
		first := strings.ToLower(strings.TrimSpace(strings.Split(xfp, ",")[0]))
		if first == "https" {
			return true
		}
	}
	if fwd != "" {
		for part := range strings.SplitSeq(fwd, ",") {
			for kv := range strings.SplitSeq(part, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "proto") &&
					strings.EqualFold(strings.Trim(strings.TrimSpace(v), `"`), "https") {
					return true
				}
			}
		}
	}
	return false
}
