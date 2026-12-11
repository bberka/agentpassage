package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestMerge(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"local deletes an account that disk edited", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts = []AccountConfig{base.Accounts[1]}
			disk := Clone(base)
			disk.Accounts[0].Name = "renamed-on-disk"
			disk.Accounts[0].MaxConcurrency = 9
			got := Merge(base, next, disk)
			if got.FindAccount("a") != nil {
				t.Fatal("local delete was resurrected over a disk edit")
			}
			if got.FindAccount("b") == nil {
				t.Fatal("untouched account was dropped")
			}
		}},
		{"disk deletes an account that local edited", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts[0].Name = "renamed-locally"
			disk := Clone(base)
			disk.Accounts = []AccountConfig{base.Accounts[1]}
			got := Merge(base, next, disk)
			kept := got.FindAccount("a")
			if kept == nil || kept.Name != "renamed-locally" {
				t.Fatalf("local edit of a disk-deleted account = %+v", kept)
			}
			if got.FindAccount("b") == nil {
				t.Fatal("untouched account was dropped")
			}
		}},
		{"each side adds an account, key, route and model", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts = append(next.Accounts, AccountConfig{ID: "local", Name: "local", Backend: "ollama", Kind: KindAPIKey, Enabled: true})
			next.Server.APIKeys = append(next.Server.APIKeys, ClientKey{ID: "k-local", Name: "local", Key: "local-key"})
			next.Routing = append(next.Routing, RoutingRule{Pattern: "local/*", Strategy: StrategyFailover})
			next.Models = append(next.Models, ModelOverride{ID: "local-model"})
			disk := Clone(base)
			disk.Accounts = append(disk.Accounts, AccountConfig{ID: "disk", Name: "disk", Backend: "deepseek", Kind: KindAPIKey, Enabled: true})
			disk.Server.APIKeys = append(disk.Server.APIKeys, ClientKey{ID: "k-disk", Name: "disk", Key: "disk-key"})
			disk.Routing = append(disk.Routing, RoutingRule{Pattern: "disk/*", Project: "work", Strategy: StrategyFailover})
			disk.Models = append(disk.Models, ModelOverride{ID: "disk-model"})
			got := Merge(base, next, disk)
			for _, id := range []string{"a", "b", "local", "disk"} {
				if got.FindAccount(id) == nil {
					t.Fatalf("missing account %s in %v", id, accountIDs(got))
				}
			}
			if got.FindAPIKey("k-local") == nil || got.FindAPIKey("k-disk") == nil || got.FindAPIKey("k1") == nil {
				t.Fatalf("keys = %+v", got.Server.APIKeys)
			}
			if !hasRoute(got, "ollama/*", "") || !hasRoute(got, "local/*", "") || !hasRoute(got, "disk/*", "work") {
				t.Fatalf("routes = %+v", got.Routing)
			}
			if !hasModel(got, "m1") || !hasModel(got, "local-model") || !hasModel(got, "disk-model") {
				t.Fatalf("models = %+v", got.Models)
			}
		}},
		{"each side edits a different field of the same account", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts[0].Name = "from-local"
			disk := Clone(base)
			disk.Accounts[0].MaxConcurrency = 9
			got := Merge(base, next, disk)
			acct := got.FindAccount("a")
			if acct == nil || acct.Name != "from-local" || acct.MaxConcurrency != 9 {
				t.Fatalf("account = %+v", acct)
			}
		}},
		{"both edit the same field and local wins", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts[0].Name = "from-local"
			disk := Clone(base)
			disk.Accounts[0].Name = "from-disk"
			got := Merge(base, next, disk)
			acct := got.FindAccount("a")
			if acct == nil || acct.Name != "from-local" {
				t.Fatalf("name = %+v", acct)
			}
		}},
		{"plain string slice changed on both sides keeps the local slice", func(t *testing.T) {
			// Models has no per-element id. A local change replaces the whole
			// slice, including entries only disk added. An unchanged slice keeps disk.
			base := mergeBase()
			next := Clone(base)
			next.Accounts[0].Models = []string{"m1", "local-only"}
			disk := Clone(base)
			disk.Accounts[0].Models = []string{"m1", "disk-only"}
			got := Merge(base, next, disk)
			if strings.Join(got.FindAccount("a").Models, ",") != "m1,local-only" {
				t.Fatalf("models = %v", got.FindAccount("a").Models)
			}
			untouched := Clone(base)
			diskOnly := Clone(base)
			diskOnly.Accounts[1].Models = []string{"m", "disk-only"}
			got = Merge(base, untouched, diskOnly)
			if strings.Join(got.FindAccount("b").Models, ",") != "m,disk-only" {
				t.Fatalf("unchanged models = %v", got.FindAccount("b").Models)
			}
		}},
		{"map entry added on one side and removed on the other", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts[0].ModelLabels = map[string]string{"m1": "One", "added": "Added"}
			next.Accounts[0].ModelEfforts = map[string][]string{"m1": {"low"}, "added": {"medium"}}
			disk := Clone(base)
			disk.Accounts[0].ModelLabels = map[string]string{"m1": "One", "old": "Edited", "disk": "Disk"}
			disk.Accounts[0].ModelEfforts = map[string][]string{"m1": {"low"}, "old": {"xhigh"}, "disk": {"high"}}
			got := Merge(base, next, disk)
			acct := got.FindAccount("a")
			if acct.ModelLabels["added"] != "Added" || acct.ModelLabels["disk"] != "Disk" || acct.ModelLabels["m1"] != "One" {
				t.Fatalf("labels = %+v", acct.ModelLabels)
			}
			if _, ok := acct.ModelLabels["old"]; ok {
				t.Fatalf("local removal lost to a disk edit: %+v", acct.ModelLabels)
			}
			if strings.Join(acct.ModelEfforts["added"], ",") != "medium" || strings.Join(acct.ModelEfforts["disk"], ",") != "high" {
				t.Fatalf("efforts = %+v", acct.ModelEfforts)
			}
			if _, ok := acct.ModelEfforts["old"]; ok {
				t.Fatalf("local removal lost to a disk edit: %+v", acct.ModelEfforts)
			}
		}},
		{"local false and zero win when disk is unchanged", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts[0].Enabled = false
			next.Accounts[0].MaxConcurrency = 0
			disk := Clone(base)
			got := Merge(base, next, disk)
			acct := got.FindAccount("a")
			if acct == nil || acct.Enabled || acct.MaxConcurrency != 0 {
				t.Fatalf("account = %+v", acct)
			}
		}},
		{"local reorder keeps order and disk add is appended", func(t *testing.T) {
			base := mergeBase()
			next := Clone(base)
			next.Accounts = []AccountConfig{base.Accounts[1], base.Accounts[0]}
			disk := Clone(base)
			disk.Accounts = append(disk.Accounts, AccountConfig{ID: "disk", Name: "disk", Backend: "deepseek", Kind: KindAPIKey, Enabled: true})
			got := Merge(base, next, disk)
			gotIDs := strings.Join(accountIDs(got), ",")
			if gotIDs != "b,a,disk" {
				t.Fatalf("order = %s", gotIDs)
			}
		}},
		{"slice of structs with no id keeps the local slice", func(t *testing.T) {
			type item struct {
				Name string
				N    int
			}
			type holder struct {
				Items []item
			}
			base := holder{Items: []item{{Name: "a", N: 1}}}
			next := holder{Items: []item{{Name: "a", N: 2}, {Name: "b", N: 3}}}
			disk := holder{Items: []item{{Name: "a", N: 9}, {Name: "c", N: 4}}}
			out := disk
			mergeStruct(reflect.ValueOf(&base).Elem(), reflect.ValueOf(&next).Elem(), reflect.ValueOf(&out).Elem())
			if len(out.Items) != 2 || out.Items[0].N != 2 || out.Items[1].Name != "b" {
				t.Fatalf("local slice was merged element-wise: %+v", out.Items)
			}
			same := holder{Items: []item{{Name: "a", N: 1}}}
			out = disk
			mergeStruct(reflect.ValueOf(&base).Elem(), reflect.ValueOf(&same).Elem(), reflect.ValueOf(&out).Elem())
			if len(out.Items) != 2 || out.Items[1].Name != "c" {
				t.Fatalf("unchanged slice dropped disk: %+v", out.Items)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.run(t) })
	}
}

func TestEveryStructSliceHasAnIDRule(t *testing.T) {
	var missing []string
	seen := map[reflect.Type]bool{}
	walkConfigTypes(&missing, reflect.TypeFor[Config](), seen, "Config")
	if len(missing) > 0 {
		t.Fatalf("slice of struct has no id rule, so merge would replace the whole slice:\n%s", strings.Join(missing, "\n"))
	}
}

func walkConfigTypes(missing *[]string, typ reflect.Type, seen map[reflect.Type]bool, path string) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || seen[typ] {
		return
	}
	seen[typ] = true
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.PkgPath != "" {
			continue
		}
		walkConfigField(missing, f.Type, seen, path+"."+f.Name)
	}
}

func walkConfigField(missing *[]string, typ reflect.Type, seen map[reflect.Type]bool, path string) {
	switch typ.Kind() {
	case reflect.Pointer:
		walkConfigField(missing, typ.Elem(), seen, path)
	case reflect.Slice:
		elem := typ.Elem()
		if elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		if elem.Kind() != reflect.Struct {
			return
		}
		if !idSlice(reflect.MakeSlice(reflect.SliceOf(elem), 0, 0)) {
			name := elem.Name()
			if name == "" {
				name = elem.String()
			}
			*missing = append(*missing, path+" is []"+name)
		}
		walkConfigTypes(missing, elem, seen, path)
	case reflect.Map:
		walkConfigField(missing, typ.Elem(), seen, path)
	case reflect.Struct:
		walkConfigTypes(missing, typ, seen, path)
	}
}

func mergeBase() *Config {
	cfg := Default()
	cfg.Server.LocalKey = "same-key"
	cfg.Server.Port = 8787
	cfg.Server.APIKeys = []ClientKey{{ID: "k1", Name: "k1", Key: "key-1", Role: KeyRoleClient}}
	cfg.Accounts = []AccountConfig{
		{
			ID: "a", Name: "alpha", Backend: "ollama", Kind: KindAPIKey, Enabled: true, MaxConcurrency: 4,
			Models:       []string{"m"},
			ModelLabels:  map[string]string{"m1": "One", "old": "Old"},
			ModelEfforts: map[string][]string{"m1": {"low"}, "old": {"high"}},
		},
		{ID: "b", Name: "beta", Backend: "ollama", Kind: KindAPIKey, Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
	}
	cfg.Routing = []RoutingRule{{Pattern: "ollama/*", Strategy: StrategyFailover}}
	cfg.Models = []ModelOverride{{ID: "m1", DisplayName: "M1"}}
	return cfg
}

func hasRoute(cfg *Config, pattern, project string) bool {
	for _, r := range cfg.Routing {
		if r.Pattern == pattern && r.Project == project {
			return true
		}
	}
	return false
}

func hasModel(cfg *Config, id string) bool {
	for _, m := range cfg.Models {
		if m.ID == id {
			return true
		}
	}
	return false
}

func accountIDs(cfg *Config) []string {
	ids := make([]string, 0, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		ids = append(ids, a.ID)
	}
	return ids
}
