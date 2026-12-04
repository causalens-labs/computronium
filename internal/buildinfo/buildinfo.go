// Package buildinfo is the version and build commit a binary reports, from the CHANGELOG.md it embeds.
//
// Each binary embeds its CHANGELOG.md with //go:embed and sets its cobra root's Version to [String] of it, so cobra
// answers --version. Package release lints those changelogs and cuts releases.
package buildinfo

import (
	"fmt"
	"runtime/debug"
	"strings"
)

// Version returns the newest ## heading of changelog, or "dev" before the first release.
func Version(changelog []byte) string {
	for line := range strings.Lines(string(changelog)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "## "); ok {
			return v
		}
	}
	return "dev"
}

// Commit returns the short build commit from VCS stamping, or "unknown".
func Commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value[:min(12, len(s.Value))]
		}
	}
	return "unknown"
}

// String formats the --version line of binary from its embedded changelog.
func String(binary string, changelog []byte) string {
	return fmt.Sprintf("%s %s (%s)", binary, Version(changelog), Commit())
}
