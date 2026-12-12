package docker

import (
	"reflect"
	"strings"
	"testing"
)

func TestOperatorLabels(t *testing.T) {
	container := map[string]string{
		"com.docker.compose.project":         "media",      // not bulwark: kept
		"bulwark.verify.break-glass":         "image says", // same as image: dropped
		"bulwark.verify.break-glass-expires": "2099-01-01T00:00:00Z",
		"bulwark.hook.pre-update":            "/hooks/mine.sh", // differs from image: operator's
		"bulwark.snapshot.dataset":           "tank/app",       // image has none: operator's
		"bulwark.risk":                       "review",         // image may ask: kept
		"bulwark.enable":                     "false",          // image may opt out: kept
	}
	image := map[string]string{
		"com.docker.compose.project":         "media",
		"bulwark.verify.break-glass":         "image says",
		"bulwark.verify.break-glass-expires": "2099-01-01T00:00:00Z",
		"bulwark.hook.pre-update":            "/hooks/theirs.sh",
		"bulwark.risk":                       "review",
		"bulwark.enable":                     "false",
	}
	got, removed := OperatorLabels(container, image)
	want := map[string]string{
		"com.docker.compose.project": "media",
		"bulwark.hook.pre-update":    "/hooks/mine.sh",
		"bulwark.snapshot.dataset":   "tank/app",
		"bulwark.risk":               "review",
		"bulwark.enable":             "false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("OperatorLabels = %v\nwant %v", got, want)
	}
	wantRemoved := []string{"bulwark.verify.break-glass", "bulwark.verify.break-glass-expires"}
	if !reflect.DeepEqual(removed, wantRemoved) {
		t.Errorf("removed = %v, want %v", removed, wantRemoved)
	}
	// The input map is not mutated.
	if _, ok := container["bulwark.verify.break-glass"]; !ok {
		t.Error("OperatorLabels must not mutate its input")
	}
}

func TestOperatorLabels_ImageOptInDropped(t *testing.T) {
	got, removed := OperatorLabels(map[string]string{"bulwark.enable": "true"}, map[string]string{"bulwark.enable": "true"})
	if _, ok := got["bulwark.enable"]; ok || len(removed) != 1 {
		t.Fatalf("an image cannot opt itself in: got %v removed %v", got, removed)
	}
}

func TestOperatorLabels_NilImageLabels(t *testing.T) {
	in := map[string]string{"bulwark.verify.break-glass": "r"}
	got, removed := OperatorLabels(in, nil)
	if got["bulwark.verify.break-glass"] != "r" || len(removed) != 0 {
		t.Fatalf("an image with no labels cannot have supplied any: got %v removed %v", got, removed)
	}
}

func TestGatedLabels(t *testing.T) {
	got := GatedLabels(map[string]string{
		"bulwark.risk":               "review",
		"bulwark.enable":             "false",
		"bulwark.verify.break-glass": "r",
		"bulwark.hook.rollback":      "/hooks/x",
		"other":                      "x",
	})
	want := []string{"bulwark.hook.rollback", "bulwark.verify.break-glass"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GatedLabels = %v, want %v", got, want)
	}
	if g := GatedLabels(map[string]string{"bulwark.enable": "true"}); len(g) != 1 {
		t.Fatalf("an opt-in is operator-only: %v", g)
	}
}

func TestParseLabels_TrustProblems(t *testing.T) {
	cases := []struct {
		name    string
		labels  map[string]string
		problem string // substring; "" means no problem expected
	}{
		{"dash dataset", map[string]string{"bulwark.snapshot.dataset": "-r"}, "would be read as an option"},
		{"dash dataset after space", map[string]string{"bulwark.snapshot.dataset": "  -o x"}, "would be read as an option"},
		{"control char dataset", map[string]string{"bulwark.snapshot.dataset": "tank/a\nb"}, "control character"},
		{"good dataset", map[string]string{"bulwark.snapshot.dataset": "tank/docker/app"}, ""},
		{"break-glass no expiry", map[string]string{"bulwark.verify.break-glass": "r"}, "break-glass must expire"},
		{"break-glass bad expiry", map[string]string{"bulwark.verify.break-glass": "r", "bulwark.verify.break-glass-expires": "tomorrow"}, "not an RFC3339"},
		{"expiry without reason", map[string]string{"bulwark.verify.break-glass-expires": "2026-01-02T15:04:05Z"}, "without bulwark.verify.break-glass"},
		{"empty break-glass", map[string]string{"bulwark.verify.break-glass": ""}, ""},
		{"valid break-glass", map[string]string{"bulwark.verify.break-glass": "r", "bulwark.verify.break-glass-expires": "2026-01-02T15:04:05Z"}, ""},
		// An expiry that has passed is a normal end of life, not a problem.
		{"past break-glass", map[string]string{"bulwark.verify.break-glass": "r", "bulwark.verify.break-glass-expires": "2000-01-02T15:04:05Z"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseLabels(tc.labels)
			joined := strings.Join(got.Problems, "; ")
			if tc.problem == "" {
				if len(got.Problems) != 0 {
					t.Fatalf("unexpected problems: %s", joined)
				}
				return
			}
			if !strings.Contains(joined, tc.problem) {
				t.Fatalf("problems %q do not mention %q", joined, tc.problem)
			}
		})
	}
	if ds := ParseLabels(map[string]string{"bulwark.snapshot.dataset": "-r"}).SnapshotDataset; ds != "" {
		t.Fatalf("an invalid dataset must not be exposed: %q", ds)
	}
}
