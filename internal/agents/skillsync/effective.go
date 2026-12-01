package skillsync

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Skill sources an EffectiveSkill comes from.
const (
	SourceLocal   = "local"
	SourceGlobal  = "global"
	SourceBuiltin = "builtin"
)

// EffectiveSkill is one skill a Team agent's spawn can see, as its
// Settings › Skills tab lists it.
type EffectiveSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	// Overrides is the source a local skill hides under the same name
	// ("local wins"); Shadowed marks that hidden entry.
	Overrides string `json:"overrides,omitempty"`
	Shadowed  bool   `json:"shadowed,omitempty"`
	// Required skills cannot be switched off (IsRequiredSkill).
	Required bool `json:"required,omitempty"`
}

// LocalSkillsDir is the project-local skill folder under projectDir.
func LocalSkillsDir(projectDir string) string {
	return filepath.Join(projectDir, ".claude", "skills")
}

// EffectiveSkills lists the skills an agent working in projectDir sees:
// its project's own (localDir) first, then the global and built-in ones
// (others, as ListSkills returns them). A local skill wins over a global
// or built-in one of the same name; the hidden one stays in the list,
// marked Shadowed, so the tab can say why.
func EffectiveSkills(localDir string, others []SkillInfo) []EffectiveSkill {
	var out []EffectiveSkill
	local := map[string]bool{}
	if entries, err := os.ReadDir(localDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			name := e.Name()
			local[name] = true
			desc := ""
			// Read the project's own file: resolveMetaForEntry would answer
			// a built-in name from the shipped copy.
			if data, err := os.ReadFile(filepath.Join(localDir, name, "SKILL.md")); err == nil {
				desc = oneLine(parseFrontmatter([]byte(trimLeadingHTMLComment(string(data))))["description"])
			}
			out = append(out, EffectiveSkill{Name: name, Description: desc, Source: SourceLocal, Required: IsRequiredSkill(name)})
		}
	}
	for _, s := range others {
		src := SourceGlobal
		if s.Builtin {
			src = SourceBuiltin
		}
		es := EffectiveSkill{Name: s.Name, Description: oneLine(s.Meta["description"]), Source: src, Required: s.Builtin && IsRequiredSkill(s.Name)}
		if local[s.Name] {
			es.Shadowed = true
			for i := range out {
				if out[i].Name == s.Name && out[i].Source == SourceLocal {
					out[i].Overrides = src
				}
			}
		}
		out = append(out, es)
	}
	rank := map[string]int{SourceLocal: 0, SourceGlobal: 1, SourceBuiltin: 2}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return rank[out[i].Source] < rank[out[j].Source]
	})
	return out
}

// defaultSkillRoots are the provider skill folders known without any
// registration, keyed by the provider label they belong to — the same
// labels DirLabel gives the home-level roots. They stay the fallback;
// a provider package adds its own with RegisterSkillRoot.
var defaultSkillRoots = []SkillRoot{
	{Provider: "claude", Rel: filepath.Join(".claude", "skills")},
	{Provider: "codex", Rel: filepath.Join(".codex", "skills")},
	{Provider: "agents", Rel: filepath.Join(".agents", "skills")},
	{Provider: "gemini", Rel: filepath.Join(".gemini", "skills")},
}

// SkillRoot is one provider skill folder: Rel inside a project, and
// Global (relative to $HOME, "" = none) for the user-level copy.
type SkillRoot struct {
	Provider string
	Rel      string
	Global   string
}

var (
	skillRootsMu    sync.Mutex
	registeredRoots []SkillRoot
)

// RegisterSkillRoot declares a provider's skill folder, so a provider
// added later is covered by the project skill listing, the global dirs
// and the usage reports without touching this package. Call it from the
// provider package's init.
func RegisterSkillRoot(r SkillRoot) {
	if r.Provider == "" || (r.Rel == "" && r.Global == "") {
		return
	}
	skillRootsMu.Lock()
	defer skillRootsMu.Unlock()
	for _, x := range registeredRoots {
		if x == r {
			return
		}
	}
	registeredRoots = append(registeredRoots, r)
}

// SkillRoots is every known provider skill folder: the defaults, then
// the registered ones.
func SkillRoots() []SkillRoot {
	skillRootsMu.Lock()
	defer skillRootsMu.Unlock()
	out := append([]SkillRoot{}, defaultSkillRoots...)
	return append(out, registeredRoots...)
}

// projectSkillRoots are the project-relative roots, one per folder.
func projectSkillRoots() []SkillRoot {
	var out []SkillRoot
	seen := map[string]bool{}
	for _, r := range SkillRoots() {
		if r.Rel == "" || seen[r.Rel] {
			continue
		}
		seen[r.Rel] = true
		out = append(out, r)
	}
	return out
}

// registeredGlobalDirs are the registered user-level roots under home,
// with their provider label.
func registeredGlobalDirs(home string) map[string]string {
	out := map[string]string{}
	for _, r := range SkillRoots() {
		if r.Global != "" {
			out[filepath.Join(home, r.Global)] = r.Provider
		}
	}
	return out
}

// ProjectSkill is one skill folder inside a project's own provider dir.
type ProjectSkill struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
}

// ListProjectSkills lists the skills a project carries itself, in every
// provider folder (.claude/skills, .codex/skills, …). A skill present in
// two folders is listed once per folder: each provider loads its own copy.
func ListProjectSkills(projectDir string) []ProjectSkill {
	if projectDir == "" {
		return nil
	}
	var out []ProjectSkill
	for _, r := range projectSkillRoots() {
		entries, err := os.ReadDir(filepath.Join(projectDir, r.Rel))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			out = append(out, ProjectSkill{Name: e.Name(), Provider: r.Provider})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Provider < out[j].Provider
	})
	return out
}
