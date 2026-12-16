package harness

import (
	"cmp"
	"os"
	"regexp"
	"slices"
	"strings"
)

// placeholderPrefix starts a credential placeholder: smolvm's SMOL_PLACEHOLDER_<NAME>_<hex>, the guest's stand-in for a
// secret that the host proxy swaps in on HTTPS headers only, refusing a request whose body holds one.
const placeholderPrefix = "SMOL_PLACEHOLDER_"

var (
	placeholderToken = regexp.MustCompile(`SMOL_PLACEHOLDER_[A-Za-z0-9_]+`)
	placeholderHex   = regexp.MustCompile(`_[0-9a-fA-F]+$`)
)

// ScrubPlaceholders replaces each credential placeholder in s by $VAR, VAR the env var holding it, so a command that
// reuses it still gets the placeholder, or else by <credential:NAME>, NAME the placeholder's. Pi's scrub extension does the same.
func ScrubPlaceholders(s string) string {
	if !strings.Contains(s, placeholderPrefix) {
		return s
	}
	type known struct{ name, value string }
	var vars []known
	for _, kv := range os.Environ() {
		if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(value, placeholderPrefix) {
			vars = append(vars, known{name, value})
		}
	}
	// The longest first, so a placeholder that prefixes another does not cut it.
	slices.SortFunc(vars, func(a, b known) int { return cmp.Compare(len(b.value), len(a.value)) })
	for _, v := range vars {
		s = strings.ReplaceAll(s, v.value, "$"+v.name)
	}
	return placeholderToken.ReplaceAllStringFunc(s, func(t string) string {
		name := placeholderHex.ReplaceAllString(strings.TrimPrefix(t, placeholderPrefix), "")
		if name == "" {
			name = "unknown"
		}
		return "<credential:" + name + ">"
	})
}
