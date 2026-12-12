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
// a whitespace-delimited token of free text (stderr). The match is greedy up
// to the LAST '@' of the token so an unencoded '@' or '/' inside a password
// cannot end the match early and leave the tail visible. A path that happens
// to contain '@' is over-redacted, which is the safe direction.
var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)[^\s]*@`)

// argUserinfo is urlUserinfo for a single argv element. One element is one
// token, so the userinfo may contain whitespace (restic rejects such a URL,
// which is exactly when the error is logged).
var argUserinfo = regexp.MustCompile(`(?s)([A-Za-z][A-Za-z0-9+.\-]*://)(.*)@`)

// wholeAssign matches an argument that is entirely NAME=value or
// --name=value; the whole value is taken, whatever it contains.
var wholeAssign = regexp.MustCompile(`(?s)^(-{0,2}[A-Za-z_][A-Za-z0-9_.\-]*)=(.*)$`)

// innerAssign matches key=value pairs embedded in a larger argument, as in an
// rclone on-the-fly remote (rclone::s3,access_key_id=X,secret_access_key=Y:b)
// or a -o option. The value ends at the next ',', ':' or whitespace.
var innerAssign = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.\-]*)=([^,:\s]*)`)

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

// takesSecretValue reports whether a bare flag (no '=') is followed by a
// secret value. Negated or "insecure" switches (--insecure-no-password,
// --no-auth) are booleans and must not swallow the next argument.
func takesSecretValue(flag string) bool {
	n := strings.ToLower(strings.TrimLeft(flag, "-"))
	if strings.HasPrefix(n, "no-") || strings.Contains(n, "-no-") || strings.Contains(n, "insecure") {
		return false
	}
	return sensitiveName(flag)
}

// redactArgs returns a copy of args safe to put in an error message, plus the
// secret values it removed so the caller can scrub them from other text (a
// child process's stderr may echo them back). It redacts:
//   - URL userinfo (restic's rest:https://user:pass@host/ repositories),
//   - the value of a sensitive flag, as "--flag value" or "--flag=value",
//   - the value of a sensitive NAME=value assignment, whole or embedded
//     (rclone on-the-fly remotes, -o key=value options).
func redactArgs(args []string) ([]string, []string) {
	out := make([]string, len(args))
	var secrets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if m := wholeAssign.FindStringSubmatch(a); m != nil && sensitiveName(m[1]) {
			secrets = append(secrets, m[2])
			out[i] = m[1] + "=" + redacted
			continue
		}
		if strings.HasPrefix(a, "-") && !strings.Contains(a, "=") && takesSecretValue(a) && i+1 < len(args) {
			out[i] = a
			i++
			secrets = append(secrets, args[i])
			out[i] = redacted
			continue
		}
		secrets = append(secrets, userinfoSecrets(a)...)
		a = argUserinfo.ReplaceAllString(a, "${1}"+redacted+"@")
		a = innerAssign.ReplaceAllStringFunc(a, func(kv string) string {
			m := innerAssign.FindStringSubmatch(kv)
			if !sensitiveName(m[1]) {
				return kv
			}
			secrets = append(secrets, m[2])
			return m[1] + "=" + redacted
		})
		out[i] = a
	}
	return out, secrets
}

// minBareUser is the shortest user-only userinfo (no password) scrubbed as a
// bare word from free text. A short user name like "backup" is not a secret
// and would mangle the message; a long one is likely a token used as the user.
const minBareUser = 16

// userinfoSecrets returns the userinfo of a URL in arg, and its password half,
// in raw, percent-decoded and percent-encoded forms, so a child process that
// prints any of those is scrubbed too.
func userinfoSecrets(arg string) []string {
	m := argUserinfo.FindStringSubmatch(arg)
	if m == nil {
		return nil
	}
	ui := m[2]
	var cands []string
	if _, pw, ok := strings.Cut(ui, ":"); ok {
		cands = append(cands, ui, pw)
	} else if len(ui) >= minBareUser {
		cands = append(cands, ui)
	}
	var out []string
	for _, c := range cands {
		out = append(out, c, url.PathEscape(c), url.QueryEscape(c))
		if dec, err := url.PathUnescape(c); err == nil {
			out = append(out, dec)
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
