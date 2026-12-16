package gateway

import (
	_ "embed"
	"net/http"

	"github.com/bberka/agentpassage/assets"
)

func (s *Server) handleAdminUsage(w http.ResponseWriter, r *http.Request) {
	period := r.URL.Query().Get("period")
	writeJSON(w, http.StatusOK, s.LiveUsagePeriod(period))
}

func (s *Server) handleUsageHub(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(usageHubHTML)
}

func (s *Server) handleFaviconSVG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(assets.LogoSVG)
}

func (s *Server) handleFaviconICO(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/favicon.svg", http.StatusFound)
}

//go:embed usage_hub.html
var usageHubHTML []byte
