package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

type configFieldSpec struct {
	Key    string
	Type   string
	Secret bool
	// section & field index path inside config.Config
	sectionIdx int
	fieldIdx   int
}

type configEntry struct {
	Key   string `json:"key"`
	Type  string `json:"type"`
	Value any    `json:"value"`
}

// cliExemptConfigFields lists config struct fields that are intentionally not
// exposed as scalar `apx config` keys (internal UI flags, or collections
// managed by dedicated commands). Adding a user-facing setting to
// internal/config/config.go with a `toml` tag automatically exposes it in
// `apx config`, enforced by TestAllConfigSettingsCoveredByCLI.
var cliExemptConfigFields = map[string]string{
	"UIConfig.OnboardingComplete":      "internal wizard completion flag",
	"UIConfig.HostAuthPromptDismissed": "internal prompt dismissal flag",
	"ServerConfig.APIKeys":             "managed by `apx keys`",
	"PrivacyConfig.CustomPatterns":     "managed by `apx privacy config`",
}

func configFieldSpecs() []configFieldSpec {
	cfgType := reflect.TypeFor[config.Config]()
	var specs []configFieldSpec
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
			f := sec.Type.Field(fi)
			if !f.IsExported() {
				continue
			}
			exemptKey := sec.Type.Name() + "." + f.Name
			if _, exempt := cliExemptConfigFields[exemptKey]; exempt {
				continue
			}
			ft := tomlTagName(f.Tag.Get("toml"))
			if ft == "" {
				continue
			}
			typName, ok := scalarTypeName(f.Type)
			if !ok {
				continue
			}
			key := secTag + "." + ft
			specs = append(specs, configFieldSpec{
				Key:        key,
				Type:       typName,
				Secret:     key == "server.local_key",
				sectionIdx: si,
				fieldIdx:   fi,
			})
		}
	}
	return specs
}

func tomlTagName(tag string) string {
	if tag == "" || tag == "-" {
		return ""
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "" || name == "-" {
		return ""
	}
	return name
}

func scalarTypeName(t reflect.Type) (string, bool) {
	if t.Kind() == reflect.Pointer {
		if t.Elem().Kind() == reflect.Bool {
			return "bool?", true
		}
		return "", false
	}
	switch t.Kind() {
	case reflect.Bool:
		return "bool", true
	case reflect.Int:
		return "int", true
	case reflect.Float64:
		return "float", true
	case reflect.String:
		return "string", true
	default:
		return "", false
	}
}

func findConfigSpec(key string) (configFieldSpec, bool) {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, sp := range configFieldSpecs() {
		if sp.Key == k {
			return sp, true
		}
	}
	return configFieldSpec{}, false
}

func configFieldValue(cfg *config.Config, sp configFieldSpec, reveal bool) any {
	v := reflect.ValueOf(cfg).Elem().Field(sp.sectionIdx).Field(sp.fieldIdx)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		return v.Elem().Interface()
	}
	if sp.Secret && !reveal {
		return secrets.Mask(v.String())
	}
	return v.Interface()
}

func formatConfigValue(val any) string {
	if val == nil {
		return "(default)"
	}
	switch x := val.(type) {
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

func setConfigField(cfg *config.Config, sp configFieldSpec, raw string) error {
	if sp.Key == "server.local_key" {
		return fmt.Errorf("use `apx config rotate-local-key --yes` to rotate server.local_key")
	}
	v := reflect.ValueOf(cfg).Elem().Field(sp.sectionIdx).Field(sp.fieldIdx)
	val := strings.TrimSpace(raw)

	switch sp.Type {
	case "bool":
		b, err := parseConfigBool(val)
		if err != nil {
			return fmt.Errorf("%s: %w", sp.Key, err)
		}
		v.SetBool(b)
	case "bool?":
		if val == "" || strings.EqualFold(val, "default") || strings.EqualFold(val, "unset") {
			v.Set(reflect.Zero(v.Type()))
		} else {
			b, err := parseConfigBool(val)
			if err != nil {
				return fmt.Errorf("%s: %w", sp.Key, err)
			}
			ptr := new(bool)
			*ptr = b
			v.Set(reflect.ValueOf(ptr))
		}
	case "int":
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("%s: expected integer, got %q", sp.Key, raw)
		}
		if err := validateConfigInt(sp.Key, n); err != nil {
			return err
		}
		v.SetInt(int64(n))
	case "float":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return fmt.Errorf("%s: expected number, got %q", sp.Key, raw)
		}
		if err := validateConfigFloat(sp.Key, f); err != nil {
			return err
		}
		v.SetFloat(f)
	case "string":
		if err := validateConfigString(sp.Key, val); err != nil {
			return err
		}
		v.SetString(val)
	}
	return nil
}

func unsetConfigField(cfg *config.Config, sp configFieldSpec) error {
	if sp.Key == "server.local_key" {
		return fmt.Errorf("use `apx config rotate-local-key --yes` to rotate server.local_key")
	}
	if sp.Key == "server.port" || sp.Key == "server.bind" {
		return fmt.Errorf("%s cannot be unset; set an explicit value", sp.Key)
	}
	v := reflect.ValueOf(cfg).Elem().Field(sp.sectionIdx).Field(sp.fieldIdx)
	v.Set(reflect.Zero(v.Type()))
	return nil
}

func parseConfigBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "on", "yes", "1":
		return true, nil
	case "false", "off", "no", "0":
		return false, nil
	default:
		return false, fmt.Errorf("expected true/false (or on/off), got %q", s)
	}
}

func validateConfigInt(key string, n int) error {
	switch key {
	case "server.port":
		if n < 1 || n > 65535 {
			return fmt.Errorf("server.port must be between 1 and 65535")
		}
	case "server.agent_silence_timeout_seconds":
		// Negative disables timeout; 0 uses default; positive sets seconds.
		return nil
	case "sessions.auto_compact_percent":
		if n != 0 && (n < 50 || n > 95) {
			return fmt.Errorf("sessions.auto_compact_percent must be 0 (off) or 50..95")
		}
	case "alerts.quota_threshold_pct":
		if n < 0 || n > 100 {
			return fmt.Errorf("alerts.quota_threshold_pct must be between 0 and 100")
		}
	default:
		if n < 0 {
			return fmt.Errorf("%s must be >= 0", key)
		}
	}
	return nil
}

func validateConfigFloat(key string, f float64) error {
	if f < 0 {
		return fmt.Errorf("%s must be >= 0", key)
	}
	return nil
}

func validateConfigString(key, s string) error {
	switch key {
	case "server.bind":
		if s == "" {
			return fmt.Errorf("server.bind cannot be empty")
		}
	case "acp.tool_activity":
		if s != "" && s != config.ToolActivityDrop && s != config.ToolActivityText {
			return fmt.Errorf("acp.tool_activity must be %q or %q", config.ToolActivityDrop, config.ToolActivityText)
		}
	case "acp.api_key_harness":
		if !slices.Contains([]string{"", config.APIKeyHarnessPi, config.APIKeyHarnessOpenCode, config.APIKeyHarnessBuiltin}, s) {
			return fmt.Errorf("acp.api_key_harness must be pi, opencode, or builtin")
		}
	case "acp.api_key_harness_mode":
		if !slices.Contains([]string{"", config.APIKeyHarnessModeManaged, config.APIKeyHarnessModeSystem, config.APIKeyHarnessModeCustom}, s) {
			return fmt.Errorf("acp.api_key_harness_mode must be managed, system, or custom")
		}
	case "catalog.mode":
		if !slices.Contains([]string{"", config.CatalogModeProvider, config.CatalogModeProviderAccount, config.CatalogModeAccount, config.CatalogModeBare}, s) {
			return fmt.Errorf("catalog.mode must be provider, provider+account, account, or bare")
		}
	}
	return nil
}

func unknownConfigKeyErr(key string) error {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "server.api_keys":
		return fmt.Errorf("server.api_keys is managed with `apx keys`")
	case "privacy.custom_patterns":
		return fmt.Errorf("privacy.custom_patterns is managed with `apx privacy config`")
	}
	return fmt.Errorf("unknown config key %q (run `apx config list` to see valid keys)", key)
}

func cmdConfig(args []string) error {
	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	return runConfigCommand(args, dataDir, os.Stdout, gateway.NotifyRunningDaemon)
}

func runConfigCommand(args []string, dataDir string, out io.Writer, notify func(*config.Config) bool) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}

	switch sub {
	case "list", "ls":
		asJSON, reveal := false, false
		for _, a := range args {
			switch a {
			case "--json":
				asJSON = true
			case "--reveal":
				reveal = true
			default:
				return fmt.Errorf("usage: apx config list [--json] [--reveal]")
			}
		}
		cfg, _, err := config.Load(dataDir)
		if err != nil {
			return err
		}
		specs := configFieldSpecs()
		entries := make([]configEntry, 0, len(specs))
		for _, sp := range specs {
			entries = append(entries, configEntry{
				Key:   sp.Key,
				Type:  sp.Type,
				Value: configFieldValue(cfg, sp, reveal),
			})
		}
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(entries)
		}
		for _, e := range entries {
			fmt.Fprintf(out, "%-38s %-7s %s\n", e.Key, e.Type, formatConfigValue(e.Value))
		}
		return nil

	case "get":
		asJSON, reveal := false, false
		var rest []string
		for _, a := range args {
			switch a {
			case "--json":
				asJSON = true
			case "--reveal":
				reveal = true
			default:
				rest = append(rest, a)
			}
		}
		if len(rest) != 1 {
			return fmt.Errorf("usage: apx config get <key> [--json] [--reveal]")
		}
		sp, ok := findConfigSpec(rest[0])
		if !ok {
			return unknownConfigKeyErr(rest[0])
		}
		cfg, _, err := config.Load(dataDir)
		if err != nil {
			return err
		}
		val := configFieldValue(cfg, sp, reveal)
		if asJSON {
			return json.NewEncoder(out).Encode(configEntry{Key: sp.Key, Type: sp.Type, Value: val})
		}
		fmt.Fprintln(out, formatConfigValue(val))
		return nil

	case "set":
		if len(args) != 2 {
			return fmt.Errorf("usage: apx config set <key> <value>")
		}
		sp, ok := findConfigSpec(args[0])
		if !ok {
			return unknownConfigKeyErr(args[0])
		}
		cfg, err := config.Update(dataDir, func(cfg *config.Config) error {
			return setConfigField(cfg, sp, args[1])
		})
		if err != nil {
			return err
		}
		reloaded := notify != nil && notify(cfg)
		val := formatConfigValue(configFieldValue(cfg, sp, false))
		if reloaded {
			fmt.Fprintf(out, "%s = %s (reloaded)\n", sp.Key, val)
		} else {
			fmt.Fprintf(out, "%s = %s\n", sp.Key, val)
		}
		return nil

	case "unset":
		if len(args) != 1 {
			return fmt.Errorf("usage: apx config unset <key>")
		}
		sp, ok := findConfigSpec(args[0])
		if !ok {
			return unknownConfigKeyErr(args[0])
		}
		cfg, err := config.Update(dataDir, func(cfg *config.Config) error {
			return unsetConfigField(cfg, sp)
		})
		if err != nil {
			return err
		}
		reloaded := notify != nil && notify(cfg)
		val := formatConfigValue(configFieldValue(cfg, sp, false))
		if reloaded {
			fmt.Fprintf(out, "%s = %s (reloaded)\n", sp.Key, val)
		} else {
			fmt.Fprintf(out, "%s = %s\n", sp.Key, val)
		}
		return nil

	case "rotate-local-key":
		yes, asJSON, reveal := false, false, false
		for _, a := range args {
			switch a {
			case "--yes", "-y":
				yes = true
			case "--json":
				asJSON = true
			case "--reveal":
				reveal = true
			default:
				return fmt.Errorf("usage: apx config rotate-local-key [--yes] [--json] [--reveal]")
			}
		}
		if !yes {
			if !confirmAction("Rotate the local API key? Existing clients must switch to the new key.") {
				fmt.Fprintln(out, "Cancelled.")
				return nil
			}
		}
		cfg, err := config.Update(dataDir, func(cfg *config.Config) error {
			cfg.Server.LocalKey = config.GenerateLocalKey()
			return nil
		})
		if err != nil {
			return err
		}
		reloaded := notify != nil && notify(cfg)
		shown := secrets.Mask(cfg.Server.LocalKey)
		if reveal {
			shown = cfg.Server.LocalKey
		}
		if asJSON {
			return json.NewEncoder(out).Encode(map[string]any{
				"key":      "server.local_key",
				"value":    shown,
				"reloaded": reloaded,
			})
		}
		if reloaded {
			fmt.Fprintf(out, "Rotated server.local_key to %s (reloaded)\n", shown)
		} else {
			fmt.Fprintf(out, "Rotated server.local_key to %s\n", shown)
		}
		return nil

	default:
		return fmt.Errorf("unknown config subcommand %q (expected list|get|set|unset|rotate-local-key)", sub)
	}
}
