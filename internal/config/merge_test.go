package config

import "testing"

func TestMergeKeepsEditsFromBothSides(t *testing.T) {
	base := Default()
	base.Server.LocalKey = "same-key"
	base.Server.Port = 8787
	base.UI.Theme = "auto"
	base.Accounts = []AccountConfig{{
		ID: "keep", Name: "keep", Backend: "ollama", Kind: KindAPIKey, Enabled: true,
	}}

	next := Clone(base)
	next.UI.Theme = "dark"
	next.Accounts = append(next.Accounts, AccountConfig{
		ID: "local", Name: "local", Backend: "ollama", Kind: KindAPIKey, Enabled: true,
	})

	disk := Clone(base)
	disk.Server.Port = 9999
	disk.Accounts = append(disk.Accounts, AccountConfig{
		ID: "remote", Name: "remote", Backend: "deepseek", Kind: KindAPIKey, Enabled: true,
	})
	disk.Accounts[0].Enabled = false

	got := Merge(base, next, disk)
	if got.UI.Theme != "dark" {
		t.Fatalf("theme = %q", got.UI.Theme)
	}
	if got.Server.Port != 9999 {
		t.Fatalf("port = %d", got.Server.Port)
	}
	if got.Server.LocalKey != "same-key" {
		t.Fatal("local key changed")
	}
	if got.FindAccount("local") == nil || got.FindAccount("remote") == nil {
		t.Fatalf("missing account: %+v", accountIDs(got))
	}
	kept := got.FindAccount("keep")
	if kept == nil || kept.Enabled {
		t.Fatal("disk edit to an untouched account was lost")
	}
}

func TestMergeLocalDeleteAndDiskAdd(t *testing.T) {
	base := Default()
	base.Server.LocalKey = "same-key"
	base.Accounts = []AccountConfig{
		{ID: "gone", Name: "gone", Backend: "ollama", Kind: KindAPIKey},
		{ID: "stay", Name: "stay", Backend: "ollama", Kind: KindAPIKey},
	}
	next := Clone(base)
	next.Accounts = []AccountConfig{base.Accounts[1]}
	disk := Clone(base)
	disk.Accounts = append(disk.Accounts, AccountConfig{ID: "added", Name: "added", Backend: "deepseek", Kind: KindAPIKey})

	got := Merge(base, next, disk)
	if got.FindAccount("gone") != nil {
		t.Fatal("local delete was resurrected")
	}
	if got.FindAccount("stay") == nil || got.FindAccount("added") == nil {
		t.Fatalf("accounts = %+v", accountIDs(got))
	}
}

func accountIDs(cfg *Config) []string {
	ids := make([]string, 0, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		ids = append(ids, a.ID)
	}
	return ids
}
