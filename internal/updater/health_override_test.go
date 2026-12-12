package updater

import (
	"testing"
	"time"
)

func TestCheckHealthTimeoutOverride(t *testing.T) {
	u := &Updater{HealthInterval: 10 * time.Second, HealthThreshold: 3, StartupGrace: 5 * time.Second}
	cases := []struct {
		d       time.Duration
		wantErr bool
	}{
		{0, false},                // no override
		{30 * time.Second, true},  // == threshold*interval
		{20 * time.Second, true},  // < threshold*interval
		{31 * time.Second, false}, // fits
	}
	for _, c := range cases {
		if err := u.checkHealthTimeoutOverride(c.d); (err != nil) != c.wantErr {
			t.Errorf("%s: err=%v wantErr=%v", c.d, err, c.wantErr)
		}
	}
	g := &Updater{StartupGrace: 30 * time.Second}
	if g.checkHealthTimeoutOverride(20*time.Second) == nil {
		t.Error("timeout <= grace: want error")
	}
	if (&Updater{}).checkHealthTimeoutOverride(3*time.Second) == nil {
		t.Error("timeout <= default grace: want error")
	}
}

// A label timeout that guarantees a rollback is refused before any Docker
// call (nil Docker would panic if the pipeline started).
func TestApplyWithOptions_RefusesImpossibleHealthTimeout(t *testing.T) {
	u := &Updater{}
	res := u.ApplyWithOptions(t.Context(), "id", "img@sha256:abc", ApplyOptions{HealthTimeout: 2 * time.Second})
	if res.Err == nil {
		t.Fatal("want refusal")
	}
}
