package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/bberka/agentpassage/internal/bundle"
	"github.com/bberka/agentpassage/internal/setup"
)

// BundleExportHomeDir resolves the home directory used to collect docs, skills
// and host MCP configs for a remote bundle export. Tests replace it so they
// never read or write the real home directory.
var BundleExportHomeDir = os.UserHomeDir

func bundleDefaultSections() []string {
	out := make([]string, 0, len(bundle.ValidSections))
	for _, s := range bundle.ValidSections {
		if s != "logins" {
			out = append(out, s)
		}
	}
	return out
}

// handleAdminBundle builds an encrypted .apxbundle from this machine and
// returns the raw encrypted bytes. The passphrase must be in the POST body and
// is never logged, echoed, or accepted from the URL. Logins are excluded unless
// the request explicitly opts in.
func (s *Server) handleAdminBundle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isEncryptedAdminRequest(r) {
		writeOpenAIError(w, http.StatusForbidden, "insecure_transport", "Bundle export requires HTTPS (or a direct loopback / SSH-forwarded connection).")
		return
	}
	if strings.Contains(strings.ToLower(r.URL.RawQuery), "passphrase") {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Passphrase must be sent in the POST body, never in the URL.")
		return
	}

	var req setup.BundleExportRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Failed to read bundle request.")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Invalid bundle request JSON.")
				return
			}
		}
	}
	if req.Passphrase == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "A passphrase is required to export a bundle.")
		return
	}

	sections := req.Sections
	if len(sections) == 0 {
		sections = bundleDefaultSections()
	}
	if req.IncludeLogins || req.FullProfile {
		if !slices.Contains(sections, "logins") {
			sections = append(sections, "logins")
		}
	}
	for _, section := range sections {
		if !slices.Contains(bundle.ValidSections, section) {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "Unknown bundle section.")
			return
		}
	}

	dataDir := s.dataDir
	homeDir, _ := BundleExportHomeDir()
	var secretMap map[string]string
	if slices.Contains(sections, "secrets") && s.secrets != nil {
		if cfg := s.Config(); cfg != nil {
			secretMap = make(map[string]string)
			for _, acct := range cfg.Accounts {
				if acct.ID == "" {
					continue
				}
				if v, err := s.secrets.Get(acct.ID); err == nil && v != "" {
					secretMap[acct.ID] = v
				}
			}
		}
	}

	b, err := bundle.Build(bundle.InventoryOptions{
		DataDir:     dataDir,
		HomeDir:     homeDir,
		APXVersion:  BuildVersion(),
		Sections:    sections,
		Secrets:     secretMap,
		FullProfile: req.FullProfile,
	})
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bundle_export_error", "Failed to build bundle: "+err.Error())
		return
	}
	raw, err := bundle.Encode(b, req.Passphrase)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "bundle_export_error", "Failed to encrypt bundle.")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="apx-bundle.apxbundle"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
