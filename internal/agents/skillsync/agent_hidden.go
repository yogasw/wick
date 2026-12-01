package skillsync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// agent_hidden.go holds the per-agent side of the global skill library: the
// note that keeps a hidden global skill out of an agent's reach on every
// provider, and the copy behind "Move to this agent".
//
// The CLIs (claude, codex, omp, opencode) discover global skills from their
// own home dirs, which every agent shares. Claude also gets a Skill(<name>)
// deny; the others take no deny list, so the prompt names the hidden skills
// instead. The wick provider builds its own catalog and simply leaves them out.

// HiddenSkillsNote is the prompt block naming the skills in skip that the
// agent must not use, or "" when none qualifies. Built-in skills are left
// out: the catalog already drops them, and the CLIs never list them.
func HiddenSkillsNote(skip []string) string {
	builtin := BuiltinNames()
	var names []string
	for _, n := range skip {
		n = strings.TrimSpace(n)
		if n == "" || builtin[n] || slices.Contains(names, n) {
			continue
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	return "## Skills switched off for this agent\n\n" +
		"Your owner switched these global skills off for you: " + strings.Join(names, ", ") + ". " +
		"Do not load, read or follow them, even when your own skill list still shows them."
}

// GlobalSkillPath is the folder of the global (not built-in) skill name in
// the first provider dir that has it, false when there is none.
func GlobalSkillPath(name string) (string, bool) {
	for _, s := range ListSkills() {
		if s.Name != name || s.Builtin || !s.IsDir {
			continue
		}
		for _, loc := range s.InProviders {
			if loc.Path != "" {
				return loc.Path, true
			}
		}
	}
	return "", false
}

// ErrSkillInProject is returned by CopySkillToProject when the project
// already carries a skill of that name.
var ErrSkillInProject = errors.New("the project already has a skill with this name")

// CopySkillToProject copies the skill folder src into projectDir's own
// skill folder (LocalSkillsDir) as name and returns the new folder. The
// source is never touched. A name already in the project is refused, so a
// skill the agent edited is never overwritten.
func CopySkillToProject(src, projectDir, name string) (string, error) {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("invalid skill name %q", name)
	}
	if projectDir == "" {
		return "", errors.New("the agent has no project folder")
	}
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("skill folder %s not found", src)
	}
	root := LocalSkillsDir(projectDir)
	dest := filepath.Join(root, name)
	if _, err := os.Lstat(dest); err == nil {
		return "", ErrSkillInProject
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	// Copy into a temp folder beside dest and rename: a failed copy never
	// leaves a half skill the agent would load.
	tmp, err := os.MkdirTemp(root, "."+name+".move-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	staged := filepath.Join(tmp, name)
	if err := os.CopyFS(staged, os.DirFS(src)); err != nil {
		return "", fmt.Errorf("copy %s: %w", name, err)
	}
	if err := os.Rename(staged, dest); err != nil {
		return "", err
	}
	return dest, nil
}
