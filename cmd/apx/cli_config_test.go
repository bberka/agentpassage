package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// TestAllConfigSettingsCoveredByCLI enforces bidirectional parity between
// internal/config/config.go and `apx config` (mirroring
// TestAllConfigSettingsCoveredByTUI in internal/tui/settings_test.go).
func TestAllConfigSettingsCoveredByCLI(t *testing.T) {
	specs := configFieldSpecs()
	byKey := map[string]configFieldSpec{}
	for _, sp := range specs {
		byKey[sp.Key] = sp
	}

	cfgType := reflect.TypeFor[config.Config]()
	for si := range cfgType.NumField() {
		sec := cfgType.Field(si)
		if sec.Type.Kind() != reflect.Struct {
			continue
		}
		secTag := tomlTagName(sec.Tag.Get("toml"))
		if secTag == "" {
			continue
		}
		for fi := range sec.Type.NumField() {
			field := sec.Type.Field(fi)
			if !field.IsExported() {
				continue
			}
			exemptKey := sec.Type.Name() + "." + field.Name
			if reason, exempt := cliExemptConfigFields[exemptKey]; exempt {
				if strings.TrimSpace(reason) == "" {
					t.Errorf("cliExemptConfigFields[%q] must state a reason", exemptKey)
				}
				continue
			}
			ft := tomlTagName(field.Tag.Get("toml"))
			if ft == "" {
				continue
			}
			key := secTag + "." + ft
			if _, ok := byKey[key]; !ok {
				t.Errorf("config field %s (%s) is not exposed by `apx config` — support its type in cmd/apx/cli_config.go or add it to cliExemptConfigFields", exemptKey, key)
			}
		}
	}

	// Also enforce coverage of every exported AccountConfig field.
	acctType := reflect.TypeFor[config.AccountConfig]()
	for i := range acctType.NumField() {
		field := acctType.Field(i)
		if !field.IsExported() {
			continue
		}
		if reason, exempt := cliExemptAccountFields[field.Name]; exempt {
			if strings.TrimSpace(reason) == "" {
				t.Errorf("cliExemptAccountFields[%q] must state a reason", field.Name)
			}
			continue
		}
		if _, ok := cliAccountFlagByField[field.Name]; !ok {
			t.Errorf("AccountConfig.%s is not covered by `apx accounts` — add its flag to cmd/apx/cli_accounts_edit.go or add it to cliExemptAccountFields", field.Name)
		}
	}
}

func TestConfigCommandLifecycleAndSecretMasking(t *testing.T) {
	dataDir := t.TempDir()
	var buf bytes.Buffer
	reloads := 0
	notify := func(*config.Config) bool {
		reloads++
		return true
	}

	// Set and get gc.enabled + gc.interval_hours.
	if err := runConfigCommand([]string{"set", "gc.enabled", "true"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("set gc.enabled: %v", err)
	}
	if !strings.Contains(buf.String(), "gc.enabled = true (reloaded)") {
		t.Fatalf("unexpected set output: %q", buf.String())
	}
	buf.Reset()
	if err := runConfigCommand([]string{"set", "gc.interval_hours", "12"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("set gc.interval_hours: %v", err)
	}
	buf.Reset()
	if err := runConfigCommand([]string{"get", "gc.interval_hours"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("get gc.interval_hours: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "12" {
		t.Fatalf("get gc.interval_hours = %q, want 12", buf.String())
	}

	// Unset restores default/zero.
	buf.Reset()
	if err := runConfigCommand([]string{"unset", "gc.interval_hours"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("unset gc.interval_hours: %v", err)
	}
	cfg, _, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.GC.Enabled || cfg.GC.IntervalHours != 0 {
		t.Fatalf("unexpected GC config after unset: %+v", cfg.GC)
	}

	// Pointer bool (*bool) set and unset.
	buf.Reset()
	if err := runConfigCommand([]string{"set", "ui.cascade_exhausted_quota", "false"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("set ui.cascade_exhausted_quota: %v", err)
	}
	cfg, _, _ = config.Load(dataDir)
	if cfg.UI.CascadeExhaustedQuota == nil || *cfg.UI.CascadeExhaustedQuota {
		t.Fatalf("expected CascadeExhaustedQuota=false, got %v", cfg.UI.CascadeExhaustedQuota)
	}
	buf.Reset()
	if err := runConfigCommand([]string{"unset", "ui.cascade_exhausted_quota"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("unset ui.cascade_exhausted_quota: %v", err)
	}
	cfg, _, _ = config.Load(dataDir)
	if cfg.UI.CascadeExhaustedQuota != nil {
		t.Fatalf("expected CascadeExhaustedQuota=nil after unset, got %v", *cfg.UI.CascadeExhaustedQuota)
	}

	// Secret masking on list and get.
	origKey := cfg.Server.LocalKey
	buf.Reset()
	if err := runConfigCommand([]string{"get", "server.local_key"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("get server.local_key: %v", err)
	}
	if strings.Contains(buf.String(), origKey) {
		t.Fatalf("server.local_key was leaked without --reveal")
	}
	buf.Reset()
	if err := runConfigCommand([]string{"list", "--json"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("list --json: %v", err)
	}
	var entries []configEntry
	if err := json.Unmarshal(buf.Bytes(), &entries); err != nil {
		t.Fatalf("decode list --json: %v", err)
	}
	if len(entries) < 25 {
		t.Fatalf("expected >=25 config keys, got %d", len(entries))
	}
	if strings.Contains(buf.String(), origKey) {
		t.Fatalf("list --json leaked server.local_key")
	}

	// Direct set/unset on server.local_key is blocked; rotate-local-key works.
	if err := runConfigCommand([]string{"set", "server.local_key", "bad"}, dataDir, &buf, notify); err == nil {
		t.Fatal("expected error when setting server.local_key directly")
	}
	buf.Reset()
	if err := runConfigCommand([]string{"rotate-local-key", "--yes"}, dataDir, &buf, notify); err != nil {
		t.Fatalf("rotate-local-key: %v", err)
	}
	cfg, _, _ = config.Load(dataDir)
	if cfg.Server.LocalKey == origKey {
		t.Fatal("rotate-local-key did not change server.local_key")
	}
	if strings.Contains(buf.String(), cfg.Server.LocalKey) {
		t.Fatal("rotate-local-key leaked new key without --reveal")
	}

	// Validation errors.
	for _, tc := range [][]string{
		{"set", "server.port", "0"},
		{"set", "sessions.auto_compact_percent", "20"},
		{"set", "alerts.quota_threshold_pct", "101"},
		{"set", "acp.tool_activity", "invalid"},
		{"set", "gc.interval_hours", "-1"},
		{"set", "server.api_keys", "[]"},
		{"set", "privacy.custom_patterns", "[]"},
	} {
		if err := runConfigCommand(tc, dataDir, &buf, notify); err == nil {
			t.Errorf("expected validation error for %v", tc)
		}
	}

	if reloads != 6 {
		t.Fatalf("reloads = %d, want 6", reloads)
	}
}
