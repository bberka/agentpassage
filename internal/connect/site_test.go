package connect

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/bberka/agentpassage/internal/descriptors"
)

// The website lists what apx supports. Adding or removing a backend, preset or
// connector must update site/src/data/ecosystem.ts too.
func TestSiteListsMatchApp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	raw, err := os.ReadFile("../../site/src/data/ecosystem.ts")
	if err != nil {
		t.Fatal(err)
	}
	site := map[string][]string{}
	for _, m := range regexp.MustCompile(`\{ id: "([^"]+)", cat: "([^"]+)"`).FindAllStringSubmatch(string(raw), -1) {
		site[m[2]] = append(site[m[2]], m[1])
	}

	reg, errs := descriptors.LoadRegistry(t.TempDir())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	app := map[string][]string{}
	for _, d := range reg.ListACP() {
		app["acp"] = append(app["acp"], d.ID)
	}
	for _, d := range reg.ListCLI() {
		app["cli"] = append(app["cli"], d.ID)
	}
	for _, p := range reg.ListPresets() {
		app["http"] = append(app["http"], p.ID)
	}
	for _, target := range ListTargets() {
		app["clients"] = append(app["clients"], target.ID)
	}

	for _, cat := range []string{"acp", "cli", "http", "clients"} {
		got, want := site[cat], app[cat]
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: site lists %v\napp has %v", cat, got, want)
		}
	}
}
