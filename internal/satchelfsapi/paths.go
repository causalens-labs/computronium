package satchelfsapi

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
	"github.com/causalens-labs/computronium/internal/satchelfsglob"
)

const (
	maxSegmentBytes = 255
	maxPathBytes    = 4096
)

// splitPath turns a bucket path into its segments; "" and "/" are the bucket root (no segments).
func splitPath(p string) ([]string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil, nil
	}
	if len(p) > maxPathBytes || !utf8.ValidString(p) {
		return nil, invalid("path is too long or not valid UTF-8")
	}
	segs := strings.Split(p, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || len(seg) > maxSegmentBytes || strings.ContainsAny(seg, "\x00\\") {
			return nil, invalid(fmt.Sprintf("invalid path segment %q", seg))
		}
	}
	return segs, nil
}

// nonRoot is splitPath for operations that need a real entry.
func nonRoot(p string) ([]string, error) {
	segs, err := splitPath(p)
	if err == nil && len(segs) == 0 {
		err = invalid("path must not be the bucket root")
	}
	return segs, err
}

// checkName applies the group's name rules and depth limit to a path being created.
func checkName(g gen.BucketGroup, segs []string) error {
	if len(segs) > int(g.BucketMaxDepth) {
		return limitErr("max_depth", fmt.Sprintf("path has %d segments, the limit is %d", len(segs), g.BucketMaxDepth))
	}
	full := strings.Join(segs, "/")
	if p, hit := satchelfsglob.Matches(g.ForbidPatterns, full); hit {
		return limitErr("name_rules", fmt.Sprintf("%q is forbidden by pattern %q", full, p))
	}
	if _, ok := satchelfsglob.Matches(g.AllowPatterns, full); ok || len(g.AllowPatterns) == 0 {
		return nil
	}
	return limitErr("name_rules", fmt.Sprintf("%q matches none of the allowed patterns", full))
}
