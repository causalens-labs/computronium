package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/causalens-labs/computronium/internal/skillzip"
)

// maxName is the longest skill name a harness gets as is: codex skips longer skills.
const maxName = 64

// skill is an Agent Skill dir with the slug its SKILL.md frontmatter names it by.
type skill struct {
	slug string
	dir  string
}

func readSkill(dir string) (skill, error) {
	content, err := os.ReadFile(filepath.Join(dir, skillzip.SkillMD)) // #nosec G304 -- skill dirs are the caller's to choose.
	if err != nil {
		return skill{}, fmt.Errorf("read skill %s: %w", dir, err)
	}
	slug, _, err := skillzip.ParseFrontmatter(content)
	if err != nil {
		return skill{}, fmt.Errorf("skill %s: %w", dir, err)
	}
	return skill{slug: slug, dir: dir}, nil
}

// resolveSkills finds each skill by name in SkillsDir, or by path when it has a slash, and checks it holds a valid SKILL.md
// with a name no other skill has.
func (m Manager) resolveSkills(refs []string) ([]skill, error) {
	skills := make([]skill, 0, len(refs))
	bySlug := map[string]string{}
	for _, ref := range refs {
		dir := ref
		if !strings.Contains(ref, "/") {
			if m.SkillsDir == "" {
				return nil, fmt.Errorf("skill %q is a slug but no skills dir is configured", ref)
			}
			dir = filepath.Join(m.SkillsDir, ref)
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, fmt.Errorf("resolve skill %s: %w", ref, err)
		}
		s, err := readSkill(abs)
		if err != nil {
			return nil, err
		}
		if other, ok := bySlug[s.slug]; ok {
			return nil, fmt.Errorf("skills %s and %s both have the slug %q", other, abs, s.slug)
		}
		bySlug[s.slug] = abs
		skills = append(skills, s)
	}
	return skills, nil
}

// capabilityManifest is the part of a capability's capability.json the harness reads.
type capabilityManifest struct {
	Skills []struct {
		Path string `json:"path"`
	} `json:"skills"`
	MCPServers []MCPServer `json:"mcp_servers"`
	// Secrets are groups of the secret keys it needs, any one key of a group doing.
	Secrets [][]string `json:"secrets"`
}

// manifests yields each CapabilitiesDir/*/capability.json by path, in dir name order; an unreadable one warns and is skipped.
func (m Manager) manifests() iter.Seq2[string, capabilityManifest] {
	return func(yield func(string, capabilityManifest) bool) {
		if m.CapabilitiesDir == "" {
			return
		}
		// Glob sorts by name; a missing dir matches nothing.
		paths, err := filepath.Glob(filepath.Join(m.CapabilitiesDir, "*", "capability.json"))
		if err != nil {
			m.Logger.Warn("skipping capabilities dir", "dir", m.CapabilitiesDir, "error", err.Error())
		}
		for _, path := range paths {
			var manifest capabilityManifest
			content, err := os.ReadFile(path) // #nosec G304 -- the worker image's own capabilities dir.
			if err == nil {
				err = json.Unmarshal(content, &manifest)
			}
			if err != nil {
				m.Logger.Warn("skipping capability manifest", "path", path, "error", err.Error())
				continue
			}
			if !yield(path, manifest) {
				return
			}
		}
	}
}

// addCapabilitySkills appends the skills each CapabilitiesDir/*/capability.json declares, in dir name order; an unreadable
// manifest, a path that is not an absolute skill dir, or a name d already links another skill under only warns.
func (m Manager) addCapabilitySkills(d driver, skills []skill) []skill {
	taken := map[string]bool{}
	for _, s := range skills {
		taken[d.skillName(s.slug)] = true
	}
	for path, manifest := range m.manifests() {
		for _, ms := range manifest.Skills {
			s, err := readSkill(ms.Path)
			switch {
			case !filepath.IsAbs(ms.Path):
				err = fmt.Errorf("skill path %q is not absolute", ms.Path)
			case err == nil && taken[d.skillName(s.slug)]:
				err = fmt.Errorf("another skill has the name %q", d.skillName(s.slug))
			}
			if err != nil {
				m.Logger.Warn("skipping capability skill", "manifest", path, "error", err.Error())
				continue
			}
			taken[d.skillName(s.slug)] = true
			skills = append(skills, s)
		}
	}
	return skills
}

// skillLinks maps the name each skill is linked under to the dir linked: the skill's own, or for a name d changes
// a view in the session dir whose SKILL.md carries the changed name.
func (m Manager) skillLinks(d driver, id string, skills []skill) (map[string]string, error) {
	links := map[string]string{}
	for _, s := range skills {
		name, dir := d.skillName(s.slug), s.dir
		if name != s.slug {
			dir = filepath.Join(m.Store.sessionDir(id), "skills", name)
			if err := writeSkillView(s.dir, dir, name); err != nil {
				return nil, err
			}
		}
		if _, ok := links[name]; ok {
			return nil, fmt.Errorf("two skills are linked as %q", name)
		}
		links[name] = dir
	}
	return links, nil
}

// shortName is name if it fits maxName, else its prefix, an underscore and a hash of the whole, so distinct names stay distinct.
func shortName(name string) string {
	if len(name) <= maxName {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return name[:maxName-9] + "_" + hex.EncodeToString(sum[:4])
}

// relinkSkills links the session's skills into its harness's skills dir again, rewriting the views of renamed skills so
// a skill changed on disk shows. A skill that cannot be read only warns and is skipped; a view that cannot be rewritten
// warns and is linked as it was.
func (m Manager) relinkSkills(session Session) error {
	links := map[string]string{}
	for _, dir := range session.Skills {
		s, err := readSkill(dir)
		if err != nil {
			m.Logger.Warn("skipping unreadable skill", "dir", dir, "error", err.Error())
			continue
		}
		name, target := session.driver().skillName(s.slug), dir
		if name != s.slug {
			target = filepath.Join(m.Store.sessionDir(session.ID), "skills", name)
			if err = writeSkillView(dir, target, name); err != nil {
				m.Logger.Warn("cannot refresh skill, using it as it was", "dir", dir, "error", err.Error())
			}
		}
		links[name] = target
	}
	return m.linkSkills(m.SkillLinks[session.Harness], links)
}

// writeSkillView makes view, replacing any earlier one, a skill named name: SKILL.md from src with that name, and a
// symlink to each other entry of src.
func writeSkillView(src, view, name string) error {
	content, err := os.ReadFile(filepath.Join(src, skillzip.SkillMD)) // #nosec G304 -- a skill dir resolveSkills accepted.
	if err != nil {
		return fmt.Errorf("read skill %s: %w", src, err)
	}
	if content, err = skillzip.Rename(content, name); err != nil {
		return fmt.Errorf("skill %s: %w", src, err)
	}
	if err = os.RemoveAll(view); err != nil {
		return fmt.Errorf("clear skill view: %w", err)
	}
	if err = os.MkdirAll(view, 0o750); err != nil {
		return fmt.Errorf("create skill view: %w", err)
	}
	if err = os.WriteFile(filepath.Join(view, skillzip.SkillMD), content, 0o600); err != nil { // #nosec G703 -- the session dir and a checked slug.
		return fmt.Errorf("write skill view: %w", err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("list skill %s: %w", src, err)
	}
	for _, entry := range entries {
		if entry.Name() == skillzip.SkillMD {
			continue
		}
		if err = os.Symlink(filepath.Join(src, entry.Name()), filepath.Join(view, entry.Name())); err != nil {
			return fmt.Errorf("link skill view entry: %w", err)
		}
	}
	return nil
}

// linkSkills makes the symlinks in a harness's own skills dir exactly links, name to target dir.
// Real dirs there are never touched, and one named like a session skill wins over it with a warning.
func (m Manager) linkSkills(dir string, links map[string]string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create harness skills dir: %w", err)
	}
	want := maps.Clone(links)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list harness skills dir: %w", err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.Type()&fs.ModeSymlink == 0 {
			if _, ok := want[entry.Name()]; ok {
				m.Logger.Warn("a skill that is not a harness link shadows a session skill", "path", path)
				delete(want, entry.Name())
			}
			continue
		}
		if target, readErr := os.Readlink(path); readErr == nil && target == want[entry.Name()] {
			delete(want, entry.Name())
			continue
		}
		if err = os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("unlink skill %s: %w", path, err)
		}
	}
	for name, target := range want {
		if err = os.Symlink(target, filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("link skill %s: %w", name, err)
		}
	}
	return nil
}

// skillNames are the names the session's readable skills are linked under, which are opencode's skill IDs.
func skillNames(session Session) []string {
	var names []string
	for _, dir := range session.Skills {
		if s, err := readSkill(dir); err == nil {
			names = append(names, session.driver().skillName(s.slug))
		}
	}
	return names
}
