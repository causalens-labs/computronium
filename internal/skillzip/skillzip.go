// Package skillzip validates and normalizes Agent Skill archives: a zip of a dir holding SKILL.md and its supporting files.
// harness reads and renames SKILL.md frontmatter with it.
package skillzip

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/goccy/go-yaml"
)

// Limits on an archive, as uploaded and as extracted.
const (
	MaxArchiveBytes      = 10 << 20
	MaxUncompressedBytes = 50 << 20
	MaxFiles             = 1000
	MaxDescriptionRunes  = 1024
	// MaxSkillMDBytes bounds SKILL.md, which a consumer inflates and may render on every view.
	MaxSkillMDBytes = 1 << 20
	// maxEntries bounds the headers read, dirs and dropped junk included.
	maxEntries = 4 * MaxFiles
)

// SkillMD is the file every skill holds at its root, with YAML frontmatter naming it.
const SkillMD = "SKILL.md"

// slugPattern is a skill slug: underscore is the only separator, so slugs pass as CLI arguments and map one-to-one onto
// hyphenated names.
var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,127}$`)

// checkSlug returns why s is not a skill slug, naming it as what, or nil.
func checkSlug(what, s string) error {
	if slugPattern.MatchString(s) {
		return nil
	}
	return fmt.Errorf("%s %q: expected string to be lowercase letters, digits and underscores, starting with a letter or digit, at most 128 characters", what, s)
}

// modTime is every normalized entry's timestamp, the earliest a zip can hold, so the archive depends only on content.
var modTime = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// InvalidError says why an archive was refused; its message is safe to return to the caller.
type InvalidError struct {
	Reason string
}

func (e *InvalidError) Error() string { return e.Reason }

func invalid(format string, args ...any) error {
	return &InvalidError{Reason: fmt.Sprintf(format, args...)}
}

// File is a regular file of a skill, at a slash-separated path relative to the skill's dir.
type File struct {
	Path string
	// Executable files are written 0755, others 0644.
	Executable bool
	Data       []byte
}

// Skill is a validated skill: its frontmatter and its files, sorted by path. Slug is the frontmatter's name field, which
// the Agent Skills format calls name.
type Skill struct {
	Slug        string
	Description string
	Files       []File
}

// Archive is a skill with its normalized zip.
type Archive struct {
	Skill
	Zip []byte
	// SHA256 is the hex digest of Zip, which changes only when the content does.
	SHA256 string
}

// Normalize validates an uploaded zip and rewrites it with sorted entries and fixed timestamps.
func Normalize(data []byte) (Archive, error) {
	skill, err := Read(data)
	if err != nil {
		return Archive{}, err
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, f := range skill.Files {
		header := new(zip.FileHeader)
		header.Name, header.Method, header.Modified = f.Path, zip.Deflate, modTime
		header.SetMode(f.mode())
		fw, createErr := w.CreateHeader(header)
		if createErr != nil {
			return Archive{}, fmt.Errorf("write %s: %w", f.Path, createErr)
		}
		if _, err = fw.Write(f.Data); err != nil {
			return Archive{}, fmt.Errorf("write %s: %w", f.Path, err)
		}
	}
	if err = w.Close(); err != nil {
		return Archive{}, fmt.Errorf("close zip: %w", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return Archive{Skill: skill, Zip: buf.Bytes(), SHA256: hex.EncodeToString(sum[:])}, nil
}

func (f File) mode() fs.FileMode {
	if f.Executable {
		return 0o755
	}
	return 0o644
}

// Read validates a skill zip: if every file sits under one top-level dir that dir is stripped, SKILL.md must be at the
// root with a valid name and description, and paths, file types and sizes are checked while extracting.
func Read(data []byte) (Skill, error) {
	var skill Skill
	if len(data) > MaxArchiveBytes {
		return skill, invalid("the archive is over %d bytes", MaxArchiveBytes)
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return skill, invalid("not a zip archive: %v", err)
	}
	if len(r.File) > maxEntries {
		return skill, invalid("the archive has over %d entries", maxEntries)
	}
	var entries []*zip.File
	for _, f := range r.File {
		name := strings.TrimSuffix(f.Name, "/")
		if err = checkPath(f.Name); err != nil {
			return skill, err
		}
		if junk(name) {
			continue
		}
		mode := f.Mode()
		switch {
		case mode&fs.ModeSymlink != 0:
			return skill, invalid("%s is a symlink", f.Name)
		case mode.IsDir():
			continue
		case !mode.IsRegular():
			return skill, invalid("%s is not a regular file", f.Name)
		}
		entries = append(entries, f)
	}
	if len(entries) > MaxFiles {
		return skill, invalid("the archive has over %d files", MaxFiles)
	}
	strip := topDir(entries)
	remaining := int64(MaxUncompressedBytes)
	seen := map[string]bool{}
	for _, f := range entries {
		p := strings.TrimPrefix(f.Name, strip)
		if seen[p] {
			return skill, invalid("%s appears twice", p)
		}
		seen[p] = true
		content, readErr := readLimited(f, &remaining)
		if readErr != nil {
			return skill, readErr
		}
		skill.Files = append(skill.Files, File{Path: p, Executable: f.Mode()&0o111 != 0, Data: content})
	}
	slices.SortFunc(skill.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	dirs := map[string]bool{}
	for _, f := range skill.Files {
		for dir := path.Dir(f.Path); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	for _, f := range skill.Files {
		if dirs[f.Path] {
			return skill, invalid("%s is both a file and a dir", f.Path)
		}
	}
	i := slices.IndexFunc(skill.Files, func(f File) bool { return f.Path == SkillMD })
	if i < 0 {
		return skill, invalid("%s is missing at the root of the archive", SkillMD)
	}
	if len(skill.Files[i].Data) > MaxSkillMDBytes {
		return skill, invalid("%s is over %d bytes", SkillMD, MaxSkillMDBytes)
	}
	skill.Slug, skill.Description, err = ParseFrontmatter(skill.Files[i].Data)
	return skill, err
}

// checkPath refuses absolute paths, .. segments and other names that would not stay inside the skill's dir.
func checkPath(name string) error {
	trimmed := strings.TrimSuffix(name, "/")
	switch {
	case strings.Contains(name, `\`):
		return invalid("%s has a backslash", name)
	case strings.HasPrefix(name, "/"):
		return invalid("%s is an absolute path", name)
	case slices.Contains(strings.Split(trimmed, "/"), ".."):
		return invalid("%s has a .. segment", name)
	case !fs.ValidPath(trimmed) || trimmed == ".":
		return invalid("%q is not a valid path", name)
	}
	return nil
}

// junk is what archivers add on their own: macOS resource forks and Finder metadata.
func junk(name string) bool {
	return name == "__MACOSX" || strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store"
}

// topDir returns "dir/" when every file sits under the same top-level dir, else "".
func topDir(entries []*zip.File) string {
	var top string
	for _, f := range entries {
		first, _, nested := strings.Cut(f.Name, "/")
		if !nested || (top != "" && first != top) {
			return ""
		}
		top = first
	}
	if top == "" {
		return ""
	}
	return top + "/"
}

// readLimited reads a file, counting its actual bytes against remaining rather than trusting its header.
func readLimited(f *zip.File, remaining *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, invalid("open %s: %v", f.Name, err)
	}
	defer rc.Close() //nolint:errcheck // read-only
	content, err := io.ReadAll(io.LimitReader(rc, *remaining+1))
	if err != nil {
		return nil, invalid("read %s: %v", f.Name, err)
	}
	if int64(len(content)) > *remaining {
		return nil, invalid("the archive is over %d bytes uncompressed", MaxUncompressedBytes)
	}
	*remaining -= int64(len(content))
	return content, nil
}

// Rename returns SKILL.md content with its frontmatter's top-level name line, the skill's slug, set to slug.
func Rename(content []byte, slug string) ([]byte, error) {
	if _, _, err := ParseFrontmatter(content); err != nil {
		return nil, err
	}
	if err := checkSlug("skill slug", slug); err != nil {
		return nil, err
	}
	lines := strings.SplitAfter(string(content), "\n")
	// Line 0 is the opening ---; ParseFrontmatter found the closing one and a string name before it.
	for i := 1; i < len(lines) && strings.TrimRight(lines[i], "\r\n") != "---"; i++ {
		if strings.HasPrefix(lines[i], "name:") {
			lines[i] = "name: " + slug + "\n"
			renamed := []byte(strings.Join(lines, ""))
			// A name the line does not hold whole (e.g. a block scalar) would not parse back as slug.
			if got, _, err := ParseFrontmatter(renamed); err != nil || got != slug {
				return nil, invalid("%s's frontmatter name is not on one line", SkillMD)
			}
			return renamed, nil
		}
	}
	return nil, invalid("%s's frontmatter has no top-level name line", SkillMD)
}

// ParseFrontmatter returns the slug (the name field) and description from SKILL.md's YAML frontmatter.
func ParseFrontmatter(content []byte) (slug, description string, err error) {
	if !utf8.Valid(content) {
		return "", "", invalid("%s is not UTF-8", SkillMD)
	}
	text := strings.ReplaceAll(strings.TrimPrefix(string(content), "\uFEFF"), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return "", "", invalid("%s must start with YAML frontmatter between --- lines", SkillMD)
	}
	block, _, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		if block, ok = strings.CutSuffix(rest, "\n---"); !ok {
			return "", "", invalid("%s's frontmatter has no closing --- line", SkillMD)
		}
	}
	var fields map[string]any
	// Strict refuses duplicate keys; other fields (license, allowed-tools, ...) are kept in the file and ignored here.
	if err = yaml.UnmarshalWithOptions([]byte(block), &fields, yaml.Strict()); err != nil {
		return "", "", invalid("%s's frontmatter is not valid YAML: %v", SkillMD, err)
	}
	slug, ok = fields["name"].(string)
	if !ok {
		return "", "", invalid("%s's frontmatter name must be a string", SkillMD)
	}
	// The name field is the skill's slug and the dir name the skill is written to.
	if err = checkSlug(SkillMD+"'s frontmatter name (the skill's slug)", slug); err != nil {
		return "", "", invalid("%s", err.Error())
	}
	description, ok = fields["description"].(string)
	description = strings.TrimSpace(description)
	if !ok || description == "" {
		return "", "", invalid("%s's frontmatter needs a description", SkillMD)
	}
	if utf8.RuneCountInString(description) > MaxDescriptionRunes {
		return "", "", invalid("%s's description is over %d characters", SkillMD, MaxDescriptionRunes)
	}
	return slug, description, nil
}

// Entry is a file of a stored archive, as listed from its headers.
type Entry struct {
	Path       string
	Size       int64
	Executable bool
}

// Contents lists a normalized archive's files and returns SKILL.md; it trusts the headers, so it is only for zips Normalize wrote.
func Contents(data []byte) ([]Entry, string, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, "", fmt.Errorf("open archive: %w", err)
	}
	entries := make([]Entry, 0, len(r.File))
	var skillMD string
	for _, f := range r.File {
		entries = append(entries, Entry{Path: f.Name, Size: int64(f.UncompressedSize64), Executable: f.Mode()&0o111 != 0}) // #nosec G115 -- bounded by MaxUncompressedBytes
		if f.Name != SkillMD {
			continue
		}
		var remaining int64 = MaxUncompressedBytes
		content, readErr := readLimited(f, &remaining)
		if readErr != nil {
			return nil, "", fmt.Errorf("read %s: %w", SkillMD, readErr)
		}
		skillMD = string(content)
	}
	return entries, skillMD, nil
}

// Write writes the skill's files under root, which must be empty, creating dirs as needed.
func (s Skill) Write(root *os.Root) error {
	for _, f := range s.Files {
		if dir := path.Dir(f.Path); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("create %s: %w", dir, err)
			}
		}
		out, err := root.OpenFile(f.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode())
		if err != nil {
			return fmt.Errorf("create %s: %w", f.Path, err)
		}
		_, err = out.Write(f.Data)
		err = errors.Join(err, out.Close())
		if err != nil {
			return fmt.Errorf("write %s: %w", f.Path, err)
		}
	}
	return nil
}
