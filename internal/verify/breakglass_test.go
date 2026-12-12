package verify

import (
	"testing"
	"time"
)

func TestParseBreakGlass(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		labels  map[string]string
		wantOK  bool
		wantExp bool
		wantNoE bool
	}{
		{"none", nil, false, false, false},
		{"empty reason", map[string]string{LabelBreakGlass: "  "}, false, false, false},
		// U10c: break-glass must expire; a reason alone is not honoured.
		{"reason only", map[string]string{LabelBreakGlass: "vendor not signed"}, false, false, true},
		{"blank expiry", map[string]string{LabelBreakGlass: "r", LabelBreakGlassExpires: "  "}, false, false, true},
		{"expiry only", map[string]string{LabelBreakGlassExpires: "2026-07-06T18:00:00Z"}, false, false, false},
		{"future expiry", map[string]string{LabelBreakGlass: "r", LabelBreakGlassExpires: "2026-07-06T18:00:00Z"}, true, false, false},
		{"expiry is now", map[string]string{LabelBreakGlass: "r", LabelBreakGlassExpires: "2026-07-06T12:00:00Z"}, false, true, false},
		{"past expiry", map[string]string{LabelBreakGlass: "r", LabelBreakGlassExpires: "2026-07-06T06:00:00Z"}, false, true, false},
		{"bad expiry", map[string]string{LabelBreakGlass: "r", LabelBreakGlassExpires: "not-a-time"}, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bg, ok := parseBreakGlass(tc.labels, now)
			if ok != tc.wantOK {
				t.Fatalf("ok=%v want %v", ok, tc.wantOK)
			}
			if bg.Expired != tc.wantExp {
				t.Fatalf("expired=%v want %v", bg.Expired, tc.wantExp)
			}
			if bg.NoExpiry != tc.wantNoE {
				t.Fatalf("noExpiry=%v want %v", bg.NoExpiry, tc.wantNoE)
			}
		})
	}
}
