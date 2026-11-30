package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeFiles creates each file with its body, and the folders above it.
func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for f, body := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// tempDir is a temporary folder with links followed, as the sandbox sees it.
func tempDir(t *testing.T) string {
	t.Helper()
	return Resolve(t.TempDir())
}

// A sandboxed agent reads the skills shared with it through the links in its
// profile, cannot change them, and still reads nothing else under the home
// folder: not a skill that is switched off, and not the SSH key.
//
//	home/.claude/skills/plain/          shared: a real folder
//	home/.claude/skills/linked -> store/linked   shared: a link, as skill installers make
//	home/.claude/skills/off/            not shared
//	home/.ssh/id                        never readable
//	profile/skills/{plain,linked}       the links apx makes
func TestSharedSkillsAreReadableAndNothingElseIs(t *testing.T) {
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			home, store, data, work := tempDir(t), tempDir(t), tempDir(t), tempDir(t)
			t.Setenv("HOME", home)
			userSkills := filepath.Join(home, ".claude", "skills")
			profile := filepath.Join(data, "profiles", "claude", "work")
			writeFiles(t, map[string]string{
				filepath.Join(userSkills, "plain", "SKILL.md"): "PLAIN-SKILL",
				filepath.Join(store, "linked", "SKILL.md"):     "LINKED-SKILL",
				filepath.Join(userSkills, "off", "SKILL.md"):   "SWITCHED-OFF-SKILL",
				filepath.Join(home, ".ssh", "id"):              "SSH-KEY",
				filepath.Join(profile, "token"):                "OWN-TOKEN",
			})
			link(t, filepath.Join(store, "linked"), filepath.Join(userSkills, "linked"))
			for _, name := range []string{"plain", "linked", "off"} {
				link(t, filepath.Join(userSkills, name), filepath.Join(profile, "skills", name))
			}
			script := `
cat "$1/skills/plain/SKILL.md" "$1/skills/linked/SKILL.md"; echo
cat "$1/skills/off/SKILL.md" "$2/.ssh/id"
echo x > "$1/skills/plain/new" && echo WROTE_SKILL
echo x >> "$1/skills/linked/SKILL.md" && echo CHANGED_SKILL
true`
			argv, env, err := AgentCommand(Agent{
				Mode: mode, DataDir: data, ProfileDir: profile, Folders: []string{work},
				Shared: []string{filepath.Join(userSkills, "plain"), filepath.Join(userSkills, "linked")},
			}, []string{"sh", "-c", script, "sh", profile, home})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), env...)
			raw, err := cmd.CombinedOutput()
			out := string(raw)
			if err != nil {
				t.Fatalf("sandboxed command failed: %v\n%s", err, out)
			}
			for _, want := range []string{"PLAIN-SKILL", "LINKED-SKILL"} {
				if !strings.Contains(out, want) {
					t.Errorf("the shared skill %s was not readable:\n%s", want, out)
				}
			}
			for _, leak := range []string{"SWITCHED-OFF-SKILL", "SSH-KEY", "WROTE_SKILL", "CHANGED_SKILL"} {
				if strings.Contains(out, leak) {
					t.Errorf("sandbox let through %s:\n%s", leak, out)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(store, "linked", "SKILL.md")); string(got) != "LINKED-SKILL" {
				t.Errorf("a shared skill was changed from inside: %q", got)
			}
		})
	}
}

// Shared paths come from the user's skill folders and MCP settings, not from
// the sandbox settings, so one that would open the sandbox is left out
// instead of trusted.
func TestShareableLeavesOutPathsThatWouldOpenTheSandbox(t *testing.T) {
	home, data, work, elsewhere := tempDir(t), tempDir(t), tempDir(t), tempDir(t)
	t.Setenv("HOME", home)
	writeFiles(t, map[string]string{
		filepath.Join(home, ".claude", "skills", "good", "SKILL.md"):   "x",
		filepath.Join(home, ".ssh", "id"):                              "x",
		filepath.Join(data, "profiles", "claude", "other", "SKILL.md"): "x",
		filepath.Join(elsewhere, "tool", "SKILL.md"):                   "x",
		filepath.Join(work, "real", "SKILL.md"):                        "x",
	})
	skillsDir := filepath.Join(home, ".claude", "skills")
	good := filepath.Join(skillsDir, "good")
	// A link kept in the home folder, which the agent cannot change.
	fine := filepath.Join(skillsDir, "fine")
	link(t, filepath.Join(elsewhere, "tool"), fine)
	// Links that lead to what the sandbox protects.
	toHome := filepath.Join(skillsDir, "to-home")
	link(t, home, toHome)
	toProfile := filepath.Join(skillsDir, "to-profile")
	link(t, filepath.Join(data, "profiles", "claude", "other"), toProfile)
	// A skill that lives in a folder the agent can write. The agent can swap
	// work/swapped for a link to anything before its next start.
	viaWork := filepath.Join(skillsDir, "via-work")
	link(t, filepath.Join(work, "swapped"), viaWork)
	link(t, filepath.Join(home, ".ssh"), filepath.Join(work, "swapped"))
	missing := filepath.Join(skillsDir, "missing")

	keep, dropped := Shareable(data, []string{work}, []string{good, fine, toHome, toProfile, viaWork, missing, good})
	if want := []string{good, fine}; !slices.Equal(keep, want) {
		t.Errorf("shared = %v, want %v", keep, want)
	}
	if want := []string{toHome, toProfile, viaWork}; !slices.Equal(dropped, want) {
		t.Errorf("left out = %v, want %v", dropped, want)
	}

	// The refusal holds through AgentCommand: the rules never name the key folder.
	old := Available
	Available = func(string) error { return nil }
	defer func() { Available = old }()
	argv, _, err := AgentCommand(Agent{
		Mode: ModeLandlock, DataDir: data, ProfileDir: filepath.Join(data, "profiles", "claude", "work"),
		Folders: []string{work}, Shared: []string{good, viaWork, toHome},
	}, []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(argv, "ro="+good) || slices.Contains(argv, "ro="+viaWork) || slices.Contains(argv, "ro="+toHome) {
		t.Errorf("rules = %v; want %s readable and the unsafe paths left out", argv, good)
	}
}

func TestUnsupportedNamesTheAgentsThatCannotBeSandboxed(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "agy", "grok"} {
		if why := Unsupported(agent, []string{agent}); why != "" {
			t.Errorf("%s: refused: %s", agent, why)
		}
	}
	for agent, want := range map[string]string{
		"opencode":   "background service",
		"gemini":     "not been mapped",
		"custom-cli": "not been mapped",
	} {
		if why := Unsupported(agent, nil); !strings.Contains(why, want) {
			t.Errorf("%s: reason = %q, want it to mention %q", agent, why, want)
		}
	}
	// Grok over ACP falls back to npx when its own command is not installed.
	if why := Unsupported("grok", []string{"npx", "-y", "@xai-official/grok", "agent", "stdio"}); !strings.Contains(why, "npx") {
		t.Errorf("grok through npx: reason = %q, want it to name npx", why)
	}
}

// A local MCP server needs its program's files: the project its script is
// in, found by the marker file at its top, or the script's own folder.
func TestServerPathsFindsTheProjectOfAScript(t *testing.T) {
	root := tempDir(t)
	script := filepath.Join(root, "mcp", "dist", "index.js")
	loose := filepath.Join(root, "loose", "server.py")
	writeFiles(t, map[string]string{
		script: "x",
		filepath.Join(root, "mcp", "package.json"): "{}",
		loose: "x",
	})
	dataFolder := filepath.Join(root, "data")
	if err := os.Mkdir(dataFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	got := ServerPaths("no-such-program-apx-test", []string{"--flag", script, "relative/path", loose, dataFolder, "/no/such/file"})
	want := []string{filepath.Join(root, "mcp"), script, filepath.Join(root, "loose"), loose, dataFolder}
	if !slices.Equal(got, want) {
		t.Errorf("ServerPaths = %v, want %v", got, want)
	}
}

// A command-line agent works in the folder its run was asked for, not in its
// profile, under both mechanisms.
func TestSandboxedProcessStartsInTheFolderAsked(t *testing.T) {
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			t.Setenv("HOME", tempDir(t))
			data, work := tempDir(t), tempDir(t)
			profile := filepath.Join(data, "profiles", "grok", "work")
			if err := os.MkdirAll(profile, 0o700); err != nil {
				t.Fatal(err)
			}
			argv, env, err := AgentCommand(Agent{Mode: mode, DataDir: data, ProfileDir: profile, Folders: []string{work}, Dir: work}, []string{"sh", "-c", "pwd"})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = work
			cmd.Env = append(os.Environ(), env...)
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != work {
				t.Errorf("started in %q (%v), want %s", out, err, work)
			}
		})
	}
}
