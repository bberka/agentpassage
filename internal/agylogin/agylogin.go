// Package agylogin tells which Google account each agy profile is signed in
// as, so apx can say which accounts need a sign-in and refuse to sign two
// profiles in as the same Google account.
package agylogin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
)

func tokenPath(profileDir string) string {
	return filepath.Join(profileDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

// Email returns the Google account the profile is signed in as, or "" when it
// holds no usable login.
func Email(profileDir string) string {
	raw, err := os.ReadFile(tokenPath(profileDir))
	if err != nil {
		return ""
	}
	var f struct {
		Email string `json:"id_token_email"`
		Token struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		} `json:"token"`
	}
	if json.Unmarshal(raw, &f) != nil || (f.Token.Access == "" && f.Token.Refresh == "") {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(f.Email))
}

// Remove signs the profile out by deleting its token file.
func Remove(profileDir string) error {
	err := os.Remove(tokenPath(profileDir))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func applies(a config.AccountConfig) bool {
	return a.Backend == "agy" && !a.UseHostProfile && (a.Kind == config.KindACP || a.Kind == config.KindCLI)
}

// Problems returns, for each agy account that cannot work as its own account,
// what is wrong. An account with no login needs one. When several accounts hold
// the same Google account, the first in config order keeps it and the rest need
// a sign-in with a different account.
func Problems(dataDir string, accts []config.AccountConfig) map[string]string {
	out := map[string]string{}
	owner := map[string]string{} // email -> "agy/name" of the first account holding it
	for _, a := range accts {
		if !applies(a) {
			continue
		}
		dir, err := config.ProfileDir(dataDir, a.Backend, a.Name)
		if err != nil {
			continue
		}
		email := Email(dir)
		switch {
		case email == "":
			out[a.ID] = "not signed in"
		case owner[email] != "":
			out[a.ID] = fmt.Sprintf("same Google account as %s; sign in with a different one", owner[email])
		default:
			owner[email] = a.Backend + "/" + a.Name
		}
	}
	return out
}

// DuplicateOf returns the other agy account already signed in as the same
// Google account as acct, or "" when it is unique or has no login.
func DuplicateOf(dataDir string, accts []config.AccountConfig, acct config.AccountConfig) string {
	if !applies(acct) {
		return ""
	}
	dir, err := config.ProfileDir(dataDir, acct.Backend, acct.Name)
	if err != nil {
		return ""
	}
	email := Email(dir)
	if email == "" {
		return ""
	}
	for _, o := range accts {
		if o.ID == acct.ID || !applies(o) {
			continue
		}
		od, err := config.ProfileDir(dataDir, o.Backend, o.Name)
		if err == nil && Email(od) == email {
			return o.Backend + "/" + o.Name
		}
	}
	return ""
}
