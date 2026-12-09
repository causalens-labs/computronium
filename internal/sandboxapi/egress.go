package sandboxapi

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// hostName is a DNS name of letters, digits and inner hyphens per label.
var hostName = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// validHostName accepts a hostname or a *.domain wildcard, never an IP.
func validHostName(h string) bool {
	name := strings.TrimPrefix(h, "*.")
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	return len(name) <= 253 && hostName.MatchString(name)
}

// validEgressHost accepts a hostname, a *.domain wildcard, an IP or a CIDR.
func validEgressHost(h string) bool {
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.Zone() == ""
	}
	if _, err := netip.ParsePrefix(h); err == nil {
		return true
	}
	return validHostName(h)
}

// covered reports whether egress to host, a hostname or wildcard, is within allowed: the same name, or a wildcard above it.
func covered(allowed []string, host string) bool {
	host = strings.ToLower(host)
	for _, a := range allowed {
		a = strings.ToLower(a)
		if a == host || (strings.HasPrefix(a, "*.") && strings.HasSuffix(host, a[1:])) {
			return true
		}
	}
	return false
}

// validEgress checks the allow list and credentials and returns the credentials as launchers take them.
func validEgress(allowed []string, in []CredentialIn, env map[string]string) ([]Credential, error) {
	var errs []error
	for _, h := range allowed {
		if !validEgressHost(h) {
			errs = append(errs, fmt.Errorf("egress_hosts: %q is not a hostname, *.domain, IP or CIDR", h))
		}
	}
	out := make([]Credential, 0, len(in))
	seen := make(map[string]bool, len(in))
	for i, c := range in {
		_, inEnv := env[c.Env]
		if !envName.MatchString(c.Env) || inEnv || seen[c.Env] {
			errs = append(errs, fmt.Errorf("credential %d: env must match %s and be unique, not also in env", i, envName))
		}
		seen[c.Env] = true
		if strings.ContainsRune(c.Value, 0) {
			errs = append(errs, fmt.Errorf("credential %d: value has a NUL byte", i))
		}
		if len(c.Hosts) == 0 {
			errs = append(errs, fmt.Errorf("credential %d: needs hosts", i))
		}
		for _, h := range c.Hosts {
			switch {
			case !validHostName(h):
				errs = append(errs, fmt.Errorf("credential %d: %q is not a hostname or *.domain", i, h))
			case len(allowed) > 0 && !covered(allowed, h):
				errs = append(errs, fmt.Errorf("credential %d: host %q is not covered by egress_hosts", i, h))
			}
		}
		out = append(out, Credential(c))
	}
	return out, errors.Join(errs...)
}

// escalatedEgress is base widened by an escalation's extra hosts; open egress (empty base) stays open.
func escalatedEgress(base, extra []string) []string {
	if len(base) == 0 {
		return nil
	}
	return slices.Concat(base, extra)
}

// smolvmEnv matches env names, in any case, the smolvm process or its libraries may read themselves, which an escalation
// credential's host var would replace: paths, the loader, proxies, TLS roots, logging. It is a denylist; passing values with
// --secret-env on credentials add, as credentialArgs does at create, would make it unneeded once smolvm supports that.
var smolvmEnv = regexp.MustCompile(`(?i)^(PATH|HOME|USER|SHELL|TMPDIR|TMP|TEMP|PWD|IFS|ENV|BASH_ENV|LANG|LC_.*|TZ|XDG_.*|` +
	`LD_.*|DYLD_.*|.*_PROXY|SSL_.*|.*_CA_BUNDLE|.*_CA_CERTS?|.*_CERT_(FILE|DIR)|OPENSSL_.*|RUST_.*|SMOLVM_.*|SANDBOX_.*|KRUN_.*|LIBKRUN_.*)$`)

// validEscalation checks what validEgress does not: its hosts, its end and its credentials' env names, which smolvm reads
// from host vars of the same names.
func validEscalation(e Escalation, creds []Credential, now time.Time) error {
	var errs []error
	for _, h := range e.EgressHosts {
		if !validEgressHost(h) {
			errs = append(errs, fmt.Errorf("escalation egress_hosts: %q is not a hostname, *.domain, IP or CIDR", h))
		}
	}
	if !e.Until.After(now) {
		errs = append(errs, errors.New("escalation until: must be in the future"))
	}
	for _, c := range creds {
		if smolvmEnv.MatchString(c.Env) {
			errs = append(errs, fmt.Errorf("escalation credential %s: env must not match %s", c.Env, smolvmEnv))
		}
	}
	return errors.Join(errs...)
}

// egressArgs are smolvm's network flags: all egress when allowed is empty, else exactly the egress hosts and ranges, on
// backend when set.
func egressArgs(allowed []string, backend string) []string {
	var args []string
	if backend != "" {
		args = []string{"--net-backend", backend}
	}
	if len(allowed) == 0 {
		return append(args, "--net")
	}
	for _, h := range allowed {
		if ip, err := netip.ParseAddr(h); err == nil {
			args = append(args, "--allow-cidr", netip.PrefixFrom(ip, ip.BitLen()).String())
		} else if p, err := netip.ParsePrefix(h); err == nil {
			args = append(args, "--allow-cidr", p.Masked().String())
		} else {
			// A pattern is exact or *.domain; --allow-host would also admit a name's subdomains.
			args = append(args, "--allow-host-pattern", h)
		}
	}
	return args
}

// credentialEnvPrefix names the smolvm process's env vars that hold credential values, so they never collide with its own.
const credentialEnvPrefix = "SANDBOX_CREDENTIAL_" //nolint:gosec // a variable name prefix, not a credential.

// credentialArgs binds each credential for machine create, and returns the env smolvm machine start reads their values from.
func credentialArgs(creds []Credential) (args, env []string) {
	for i, c := range creds {
		hostVar := credentialEnvPrefix + strconv.Itoa(i)
		args = append(args,
			"--credential", "c"+strconv.Itoa(i)+"="+c.Env+"@"+strings.Join(c.Hosts, ","),
			// The value comes from hostVar, not from a host var named like the guest's.
			"--secret-env", c.Env+"="+hostVar)
		env = append(env, hostVar+"="+c.Value)
	}
	return args, env
}

// escalationArgs binds each escalation credential as e<i> for machine create or credentials add, and returns the env they
// and machine start read its value from: a host var named like the guest's, as credentials add takes no --secret-env.
func escalationArgs(creds []Credential) (args, env []string) {
	for i, c := range creds {
		args = append(args, "--credential", "e"+strconv.Itoa(i)+"="+c.Env+"@"+strings.Join(c.Hosts, ","))
		env = append(env, c.Env+"="+c.Value)
	}
	return args, env
}
