package snapshot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Test credentials are obviously fake; the repository host is example.com.
const (
	testUser     = "bulwark-backup"
	testPassword = "not-a-real-pw%40with%2Fslash"
	testPwPlain  = "not-a-real-pw@with/slash" // testPassword, percent-decoded
	testRepo     = "rest:https://" + testUser + ":" + testPassword + "@backup.example.com:8000/repo"
)

// assertNoCredential fails if s contains any form of the test credential.
func assertNoCredential(t *testing.T, where, s string) {
	t.Helper()
	for _, leak := range []string{testPassword, testPwPlain, testUser + ":", "not-a-real-pw"} {
		if strings.Contains(s, leak) {
			t.Errorf("%s leaks credential fragment %q:\n%s", where, leak, s)
		}
	}
}

func TestRedactArgs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"restic repo url", []string{"--repo", testRepo, "--password-file", "/run/secrets/restic", "snapshots"},
			[]string{"--repo", "rest:https://***@backup.example.com:8000/repo", "--password-file", "/run/secrets/restic", "snapshots"}},
		{"url with unencoded @ and /", []string{"s3:https://AKIDEXAMPLE:a/b@c@s3.example.com/bucket"},
			[]string{"s3:https://***@s3.example.com/bucket"}},
		{"user-only userinfo (token as user)", []string{"https://tok3n@git.example.com/r"},
			[]string{"https://***@git.example.com/r"}},
		{"sftp form has no secret", []string{"sftp:user@host.example.com:/srv/restic"},
			[]string{"sftp:user@host.example.com:/srv/restic"}},
		{"password flag, separate value", []string{"--password", "hunter-two", "x"},
			[]string{"--password", "***", "x"}},
		{"password flag, inline value", []string{"--password=hunter-two"}, []string{"--password=***"}},
		{"token flag", []string{"--api-token", "abc", "--tag", "bulwark"}, []string{"--api-token", "***", "--tag", "bulwark"}},
		{"env-style secret", []string{"RESTIC_PASSWORD=hunter-two", "AWS_SECRET_ACCESS_KEY=zzz"},
			[]string{"RESTIC_PASSWORD=***", "AWS_SECRET_ACCESS_KEY=***"}},
		{"env-style _FILE path stays", []string{"RESTIC_PASSWORD_FILE=/run/secrets/restic"},
			[]string{"RESTIC_PASSWORD_FILE=/run/secrets/restic"}},
		{"plain args untouched", []string{"snapshot", "-r", "tank/data@bulwark-x"}, []string{"snapshot", "-r", "tank/data@bulwark-x"}},
		{"dangling sensitive flag", []string{"--password"}, []string{"--password"}},
		{"rclone on-the-fly remote", []string{"--repo", "rclone::s3,access_key_id=AKIDEXAMPLE,secret_access_key=SEKRIT:bucket"},
			[]string{"--repo", "rclone::s3,access_key_id=***,secret_access_key=***:bucket"}},
		{"rclone sftp pass", []string{"rclone::sftp,host=h.example.com,user=u,pass=OBSC:/srv"},
			[]string{"rclone::sftp,host=h.example.com,user=u,pass=***:/srv"}},
		{"-o option", []string{"-o", "s3.secret-key=ZZZ", "-o", "s3.region=x"},
			[]string{"-o", "s3.secret-key=***", "-o", "s3.region=x"}},
		{"whitespace in userinfo", []string{"rest:https://u:pa ss\nword@h.example.com/"},
			[]string{"rest:https://***@h.example.com/"}},
		{"boolean sensitive switch keeps next arg", []string{"--insecure-no-password", "backup", "/srv"},
			[]string{"--insecure-no-password", "backup", "/srv"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := redactArgs(tc.in)
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Fatalf("redactArgs(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestScrubRemovesEchoedSecrets(t *testing.T) {
	_, secrets := redactArgs([]string{"--repo", testRepo, "--password", "hunter-two"})
	in := "Fatal: unable to open " + testRepo + ": auth for " + testUser + ":" + testPwPlain +
		" failed; pw " + testPwPlain + "; flag hunter-two"
	got := scrub(in, secrets)
	assertNoCredential(t, "scrub output", got)
	if strings.Contains(got, "hunter-two") {
		t.Errorf("scrub kept flag secret: %s", got)
	}
	if !strings.Contains(got, "backup.example.com") {
		t.Errorf("scrub removed non-secret context: %s", got)
	}
}

func TestScrubDoesNotMangleNonSecrets(t *testing.T) {
	// A short user-only userinfo is not a secret; "backup" must survive.
	_, secrets := redactArgs([]string{"--repo", "rest:https://backup@h.example.com/", "backup", "/srv"})
	got := scrub("restic backup /srv failed", secrets)
	if got != "restic backup /srv failed" {
		t.Errorf("scrub mangled non-secret text: %q", got)
	}
}

func TestScrubCatchesReencodedPassword(t *testing.T) {
	// argv holds the raw '@'; the child prints the percent-encoded form.
	_, secrets := redactArgs([]string{"rest:https://u:p@ss-word-x@h.example.com/"})
	got := scrub("auth failed for p%40ss-word-x and p@ss-word-x", secrets)
	if strings.Contains(got, "ss-word-x") {
		t.Errorf("scrub kept an encoded form of the password: %q", got)
	}
}

func requireShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
}

// TestExecRunnerRedactsCredentials runs a real child process that fails and
// echoes its whole argv (and the decoded password) to stderr, as a verbose
// tool might.
func TestExecRunnerRedactsCredentials(t *testing.T) {
	requireShell(t)
	script := `printf '%s\n' "$@" >&2; echo "auth failed for ` + testPwPlain + `" >&2; exit 3`
	_, err := ExecRunner{}.Run(context.Background(), "sh", "-c", script, "sh",
		"--repo", testRepo, "--password-file", "/run/secrets/restic")
	if err == nil {
		t.Fatal("expected error from failing command")
	}
	msg := err.Error()
	assertNoCredential(t, "error", msg)
	for _, want := range []string{"rest:https://***@backup.example.com:8000/repo", "/run/secrets/restic", "exit status 3"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lost useful context %q:\n%s", want, msg)
		}
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("error should still wrap *exec.ExitError: %v", err)
	}
	if len(ee.Stderr) != 0 {
		t.Errorf("wrapped ExitError still carries raw stderr (%d bytes)", len(ee.Stderr))
	}
}

// TestResticErrorsNeverLeakRepoCredentials drives every ResticBackend
// operation against a fake restic binary that fails and echoes its argv,
// then logs each error the way the daemon does, and checks neither the
// error text nor the log line holds the repository credential.
func TestResticErrorsNeverLeakRepoCredentials(t *testing.T) {
	requireShell(t)
	dir := t.TempDir()
	fake := filepath.Join(dir, "restic")
	body := "#!/bin/sh\necho \"Fatal: repository $2 unreachable\" >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(body), 0o700); err != nil { // #nosec G306 -- test fixture must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	b := NewRestic(testRepo, "/run/secrets/restic", nil)
	ctx := context.Background()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	_, errSnap := b.Snapshot(ctx, "/srv/app", "pre-update")
	errRestore := b.Restore(ctx, "abc123")
	errDestroy := b.Destroy(ctx, "abc123")
	_, errList := b.List(ctx, "/srv/app")

	for name, err := range map[string]error{"snapshot": errSnap, "restore": errRestore, "destroy": errDestroy, "list": errList} {
		if err == nil {
			t.Fatalf("%s: expected error from failing restic", name)
		}
		assertNoCredential(t, name+" error", err.Error())
		if !strings.Contains(err.Error(), "backup.example.com") {
			t.Errorf("%s: error lost the repository host: %v", name, err)
		}
		logger.Warn("snapshot failed", "op", name, "err", err)
	}
	assertNoCredential(t, "log output", logBuf.String())
}
