// Package envconfig renders the Environment section of --help from a caarlos0/env Config struct.
package envconfig

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Help lists every `env`-tagged field of T as "NAME  help (required|default: X)".
// Fields read the description from a `help` tag; a dynamic default can be described with `helpDefault`.
func Help[T any]() string {
	type row struct{ name, text string }
	var rows []row
	width := 0
	for f := range reflect.TypeFor[T]().Fields() {
		tag, ok := f.Tag.Lookup("env")
		if !ok {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		var marker string
		switch flags := strings.Split(opts, ","); {
		case slices.Contains(flags, "required") || slices.Contains(flags, "notEmpty"):
			marker = "required"
		case f.Tag.Get("helpDefault") != "":
			marker = "default: " + f.Tag.Get("helpDefault")
		case f.Tag.Get("envDefault") != "":
			marker = "default: " + f.Tag.Get("envDefault")
		default:
			marker = "optional"
		}
		rows = append(rows, row{name, fmt.Sprintf("%s (%s)", f.Tag.Get("help"), marker)})
		width = max(width, len(name))
	}
	lines := []string{"Environment:"}
	for _, r := range rows {
		lines = append(lines, fmt.Sprintf("  %-*s  %s", width, r.name, r.text))
	}
	return strings.Join(lines, "\n")
}
