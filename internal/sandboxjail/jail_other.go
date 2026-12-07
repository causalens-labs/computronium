//go:build !linux

package sandboxjail

import "errors"

var errLinuxOnly = errors.New("namespaces are linux only")

func jail(string) int     { return fail(modeJail, errLinuxOnly) }
func jailWait(string) int { return fail(modeWait, errLinuxOnly) }
func jailInit(string) int { return fail(modeInit, errLinuxOnly) }
func enter(string) int    { return fail(modeEnter, errLinuxOnly) }
func asRoot([]string) int { return fail(modeRoot, errLinuxOnly) }
func mapped([]string) int { return fail(modeMapped, errLinuxOnly) }
