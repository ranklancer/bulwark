package snapshot

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// redacted replaces every secret that ExecRunner removes from error text.
const redacted = "***"

// urlUserinfo matches the userinfo part of any scheme://userinfo@ URL inside
// a whitespace-delimited token. The match is greedy up to the LAST '@' of the
// token so an unencoded '@' or '/' inside a password cannot end the match
// early and leave the tail visible. A path that happens to contain '@' is
// over-redacted, which is the safe direction.
var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)[^\s]*@`)

// envAssign matches NAME=value arguments (env-style assignments).
var envAssign = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

// sensitiveName reports whether a flag or variable name names a secret value.
// Names ending in "file" (--password-file, RESTIC_PASSWORD_FILE) name a path,
// not a secret, and stay visible so operators can debug the configuration.
func sensitiveName(name string) bool {
	n := strings.ToLower(strings.TrimLeft(name, "-"))
	if strings.HasSuffix(n, "file") {
		return false
	}
	for _, w := range []string{"pass", "secret", "token", "key", "auth", "credential"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// redactArgs returns a copy of args safe to put in an error message, plus the
// secret values it removed so the caller can scrub them from other text (a
// child process's stderr may echo them back). It redacts:
//   - URL userinfo (restic's rest:https://user:pass@host/ repositories),
//   - the value of a sensitive flag, as "--flag value" or "--flag=value",
//   - the value of a sensitive NAME=value assignment.
func redactArgs(args []string) ([]string, []string) {
	out := make([]string, len(args))
	var secrets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "-") && strings.Contains(a, "="):
			name, val, _ := strings.Cut(a, "=")
			if sensitiveName(name) {
				secrets = append(secrets, val)
				out[i] = name + "=" + redacted
				continue
			}
		case strings.HasPrefix(a, "-") && sensitiveName(a) && i+1 < len(args):
			out[i] = a
			i++
			secrets = append(secrets, args[i])
			out[i] = redacted
			continue
		case envAssign.MatchString(a):
			m := envAssign.FindStringSubmatch(a)
			if sensitiveName(m[1]) {
				secrets = append(secrets, m[2])
				out[i] = m[1] + "=" + redacted
				continue
			}
		}
		secrets = append(secrets, userinfoSecrets(a)...)
		out[i] = urlUserinfo.ReplaceAllString(a, "${1}"+redacted+"@")
	}
	return out, secrets
}

// userinfoSecrets returns every userinfo string in s, and the password half
// of each, in both raw and percent-decoded form, so a child process that
// prints the decoded credential is scrubbed too.
func userinfoSecrets(s string) []string {
	var out []string
	for _, m := range urlUserinfo.FindAllStringSubmatchIndex(s, -1) {
		// m[3] is the end of the scheme group; the match ends with '@'.
		ui := s[m[3] : m[1]-1]
		cands := []string{ui}
		if _, pw, ok := strings.Cut(ui, ":"); ok {
			cands = append(cands, pw)
		}
		for _, c := range cands {
			out = append(out, c)
			if dec, err := url.PathUnescape(c); err == nil && dec != c {
				out = append(out, dec)
			}
		}
	}
	return out
}

// scrub removes URL userinfo and every known secret from s. Secrets are
// replaced longest first so a secret that contains another is removed whole.
func scrub(s string, secrets []string) string {
	s = urlUserinfo.ReplaceAllString(s, "${1}"+redacted+"@")
	sorted := make([]string, 0, len(secrets))
	for _, v := range secrets {
		if v != "" {
			sorted = append(sorted, v)
		}
	}
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, v := range sorted {
		s = strings.ReplaceAll(s, v, redacted)
	}
	return s
}
