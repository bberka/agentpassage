// Package skills finds the user's agent skills (folders holding a SKILL.md),
// so apx can list them to its host and share them with isolated agent profiles.
package skills

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type Skill struct {
	Name        string
	Description string
	Path        string // absolute path of SKILL.md
}

// Discover lists project skills under cwd and then user skills under home. The
// first skill with a name wins, so a project can override a user skill.
func Discover(home, cwd string) []Skill {
	var roots []string
	for _, base := range []string{cwd, home} {
		if filepath.IsAbs(base) {
			roots = append(roots, filepath.Join(base, ".agents", "skills"), filepath.Join(base, ".claude", "skills"))
		}
	}
	seen := make(map[string]bool)
	var out []Skill
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			sk, ok := read(filepath.Join(root, e.Name(), "SKILL.md"), e.Name())
			if ok && !seen[sk.Name] {
				seen[sk.Name] = true
				out = append(out, sk)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// read parses the name and description from a SKILL.md frontmatter block.
func read(path, dirName string) (Skill, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Skill{}, false
	}
	defer f.Close()
	sk := Skill{Name: dirName, Path: path}
	sc := bufio.NewScanner(f)
	if sc.Scan() && strings.TrimSpace(sc.Text()) == "---" {
		inDescription := false
		for sc.Scan() {
			line := sc.Text()
			if strings.TrimSpace(line) == "---" {
				break
			}
			// Indented lines continue a block or folded description.
			if inDescription && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
				sk.Description = strings.TrimSpace(sk.Description + " " + strings.TrimSpace(line))
				continue
			}
			inDescription = false
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			value = unquote(strings.TrimSpace(value))
			switch key {
			case "name":
				if value != "" {
					sk.Name = value
				}
			case "description":
				inDescription = true
				if value != "" && strings.Trim(value, ">|+-") != "" {
					sk.Description = value
				}
			}
		}
	}
	return sk, validName.MatchString(sk.Name)
}

func unquote(s string) string {
	if v, err := strconv.Unquote(s); err == nil {
		return v
	}
	return strings.Trim(s, `'"`)
}

var mention = regexp.MustCompile(`(?:^|\s)\$([A-Za-z0-9][A-Za-z0-9._:-]*)`)

// Instructions tells an agent where to find each skill the text mentions as
// "$name", so a skill works even in an agent that does not load it itself. It
// returns "" when the text names none of them.
func Instructions(text string, available []Skill) string {
	byName := make(map[string]Skill, len(available))
	for _, s := range available {
		byName[s.Name] = s
	}
	var lines []string
	seen := make(map[string]bool)
	for _, m := range mention.FindAllStringSubmatch(text, -1) {
		name := strings.TrimRight(m[1], ".:")
		if s, ok := byName[name]; ok && !seen[name] {
			seen[name] = true
			lines = append(lines, "$"+name+" is a skill: read "+s.Path+" and follow it.")
		}
	}
	return strings.Join(lines, "\n")
}

// agentDirs maps an agent to the folders its own skills live in (under the
// user's home) and the folder it reads them from inside an isolated profile.
// agents marks the ones whose profile also hides ~/.agents/skills.
var agentDirs = map[string]struct {
	own    []string
	dest   string
	agents bool
}{
	"claude":    {[]string{".claude/skills"}, "skills", true},
	"codex":     {[]string{".codex/skills"}, "skills", false},
	"agy":       {[]string{".gemini/config/skills"}, ".gemini/config/skills", true},
	"grok":      {[]string{".grok/skills"}, ".grok/skills", true},
	"cursor":    {[]string{".cursor/skills"}, ".cursor/skills", true},
	"gemini":    {[]string{".gemini/skills"}, ".gemini/skills", false},
	"pi":        {[]string{".pi/agent/skills"}, "skills", false},
	"opencode":  {[]string{".config/opencode/skills", ".config/opencode/skill"}, ".config/opencode/skills", false},
	"cline":     {[]string{".cline/skills"}, ".cline/skills", true},
	"muse-code": {[]string{".config/muse/skills", ".claude/skills", ".codex/skills"}, ".config/muse/skills", true},
}

// group is one folder in a profile and the user's folders whose skills are
// linked into it. Both are relative: dest to the profile, sources to the home.
type group struct {
	dest    string
	sources []string
}

// groups returns what agent's profile gets. Skills added to the agent itself
// win over same-named ones in ~/.agents/skills. An agent apx has no entry for
// gets the skills under ~/.config that its profile hides: its own and the
// shared ~/.config/agents/skills.
func groups(agent string) []group {
	d, ok := agentDirs[agent]
	if !ok {
		var out []group
		for _, name := range []string{strings.TrimSuffix(agent, "-acp"), "agents"} {
			if validName.MatchString(name) {
				dir := filepath.Join(".config", name, "skills")
				out = append(out, group{dir, []string{dir}})
			}
		}
		return out
	}
	sources := slices.Clone(d.own)
	if d.agents {
		sources = append(sources, filepath.Join(".agents", "skills"))
	}
	return []group{{d.dest, sources}}
}

func (g group) under(home string) []string {
	out := make([]string, len(g.sources))
	for i, s := range g.sources {
		out[i] = filepath.Join(home, s)
	}
	return out
}

// ShareWithProfile links the user's skills for agent into its isolated profile.
func ShareWithProfile(agent, home, profileDir string, off []string) error {
	for _, g := range groups(agent) {
		if err := Share(filepath.Join(profileDir, g.dest), off, g.under(home)...); err != nil {
			return err
		}
	}
	return nil
}

// SharedFolders lists the skill folders ShareWithProfile links for agent, so
// a sandboxed agent can be allowed to read them. It reads the user's folders,
// never the profile, which the agent can write.
func SharedFolders(agent, home string, off []string) []string {
	var out []string
	for _, g := range groups(agent) {
		folders, _ := shared(off, g.under(home))
		out = append(out, folders...)
	}
	return out
}

// shared lists the skill folders in sources, without the skills named in off.
// The first source with a folder name wins.
func shared(off, sources []string) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, source := range sources {
		entries, err := os.ReadDir(source)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return out, err
		}
		for _, e := range entries {
			target := filepath.Join(source, e.Name())
			sk, ok := read(filepath.Join(target, "SKILL.md"), e.Name())
			if sk.Path == "" || (ok && slices.Contains(off, sk.Name)) || seen[e.Name()] {
				continue
			}
			seen[e.Name()] = true
			out = append(out, target)
		}
	}
	return out, nil
}

// Share links each skill found in the source folders into dir, except the ones
// named in off. The first source with a name wins. Entries already in dir are
// never replaced, and the only ones removed are links into a source whose skill
// is gone or switched off. If dir itself is already a symlink or junction to
// one of sources, Share leaves it untouched so it never mutates a source dir.
func Share(dir string, off []string, sources ...string) error {
	if isLinkToSource(dir, sources) {
		return nil
	}
	if err := prune(dir, off, sources); err != nil {
		return err
	}
	// A source that cannot be read still leaves the earlier ones linked.
	targets, readErr := shared(off, sources)
	for _, target := range targets {
		link := filepath.Join(dir, filepath.Base(target))
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.Symlink(target, link); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return readErr
}

func isLinkToSource(dir string, sources []string) bool {
	target, err := os.Readlink(dir)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dir), target)
	}
	return containsPath(sources, target)
}

func prune(dir string, off, sources []string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		link := filepath.Join(dir, e.Name())
		target, err := os.Readlink(link)
		if err != nil {
			continue
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		if !containsPath(sources, filepath.Dir(target)) {
			continue
		}
		sk, ok := read(filepath.Join(target, "SKILL.md"), filepath.Base(target))
		if _, err := os.Stat(filepath.Join(target, "SKILL.md")); !os.IsNotExist(err) && !(ok && slices.Contains(off, sk.Name)) {
			continue
		}
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func containsPath(paths []string, target string) bool {
	normTarget := normalizePath(target)
	for _, p := range paths {
		if samePath(p, normTarget) {
			return true
		}
	}
	return false
}

func normalizePath(p string) string {
	p = strings.TrimPrefix(p, `\\?\`)
	return filepath.Clean(p)
}

func samePath(a, b string) bool {
	na, nb := normalizePath(a), normalizePath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}
