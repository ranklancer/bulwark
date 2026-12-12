package config

import (
	"strings"
	"testing"
	"time"
)

// S4: documents after the first used to be silently ignored.
func TestLoad_RejectsMultipleYAMLDocuments(t *testing.T) {
	_, err := Load(writeTemp(t, "docker:\n  host: unix:///x.sock\n---\nlogging:\n  level: debug\n"))
	if err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("err = %v, want multiple-documents rejection", err)
	}
	if _, err := Load(writeTemp(t, "---\ndocker:\n  host: unix:///x.sock\n")); err != nil {
		t.Fatalf("single document with leading marker must load: %v", err)
	}
}

// S5: health.timeout bounds.
func TestHealthTimeoutBounds(t *testing.T) {
	for _, c := range []struct {
		val string
		ok  bool
	}{
		{"1s", true}, {"1h", true}, {"500ms", false}, {"61m", false}, {"500h", false},
	} {
		_, err := Load(writeTemp(t, "health:\n  timeout: "+c.val+"\n  interval: 500ms\n  grace_period: 500ms\n"))
		if (err == nil) != c.ok {
			t.Errorf("health.timeout %s: err = %v, want ok=%v", c.val, err, c.ok)
		}
	}
}

// S6: threshold*interval must fit inside the timeout.
func TestHealthThresholdMustFitTimeout(t *testing.T) {
	cases := []struct {
		yaml string
		ok   bool
	}{
		{"health:\n  timeout: 60s\n  interval: 2s\n  threshold: 29\n", true},
		{"health:\n  timeout: 60s\n  interval: 2s\n  threshold: 30\n", false},
		{"health:\n  threshold: 100\n", false}, // against the built-in 60s/2s
		{"health:\n  timeout: 10s\n  interval: 10s\n", false},
	}
	for _, c := range cases {
		_, err := Load(writeTemp(t, c.yaml))
		if (err == nil) != c.ok {
			t.Errorf("%q: err = %v, want ok=%v", c.yaml, err, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "health.") {
			t.Errorf("%q: error does not name the health keys: %v", c.yaml, err)
		}
	}
	if _, err := Load(writeTemp(t, "health:\n  threshold: -1\n")); err == nil {
		t.Error("negative threshold accepted")
	}
}

// N1: for consumed keys whose effect is cheap to prove, the value set in the
// file must arrive in the runtime structure that consumers read.
func TestConsumedKeysRoundTripIntoRuntimeStructs(t *testing.T) {
	c, err := Load(writeTemp(t, `
health:
  timeout: 90s
  interval: 3s
  threshold: 4
  grace_period: 12s
classification:
  default_risk: breaking
  changelog_max_chars: 123
  policies:
    patch: review
`))
	if err != nil {
		t.Fatal(err)
	}
	hs, err := c.HealthSettings()
	if err != nil {
		t.Fatal(err)
	}
	if hs.Timeout.String() != "1m30s" || hs.Interval.String() != "3s" || hs.Threshold != 4 || hs.GracePeriod.String() != "12s" {
		t.Errorf("health block did not round-trip: %+v", hs)
	}
	cc := c.ClassifierConfig()
	if cc.Policy.Default.String() != "breaking" || cc.Policy.Patch.String() != "review" || cc.ChangelogMaxChars != 123 {
		t.Errorf("classification block did not round-trip: %+v", cc)
	}
}

func TestLoad_TrailingEmptyDocumentAllowed(t *testing.T) {
	for _, tail := range []string{"---\n", "---\n---\n", "...\n---\n# just a comment\n"} {
		if _, err := Load(writeTemp(t, "docker:\n  host: unix:///x.sock\n"+tail)); err != nil {
			t.Errorf("tail %q: %v", tail, err)
		}
	}
	_, err := Load(writeTemp(t, "docker:\n  host: unix:///x.sock\n---\n---\nlogging:\n  level: debug\n"))
	if err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("empty then non-empty doc: err = %v, want rejection", err)
	}
}

func TestCheckHealthCombination_Grace(t *testing.T) {
	if err := CheckHealthCombination(HealthSettings{Timeout: 10 * time.Second, GracePeriod: 10 * time.Second}); err == nil {
		t.Error("grace >= timeout: want error")
	}
	if err := CheckHealthCombination(HealthSettings{}); err != nil {
		t.Errorf("defaults: %v", err)
	}
}
