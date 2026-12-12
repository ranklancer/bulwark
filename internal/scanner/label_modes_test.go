package scanner

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/ranklancer/bulwark/internal/classifier"
	"github.com/ranklancer/bulwark/internal/config"
	"github.com/ranklancer/bulwark/internal/docker"
)

const lmImage = "lscr.io/linuxserver/sonarr:4.0.10-ls45"

func lmScan(t *testing.T, mode string, labels, imageLabels map[string]string, inspectable bool) (Result, *fakeRegistry) {
	t.Helper()
	images := map[string]*docker.ImageInspect{}
	if inspectable {
		images["sha256:img"] = &docker.ImageInspect{Labels: imageLabels}
	}
	fd := &fakeDocker{
		containers: []docker.Container{{ID: "c1", Name: "sonarr", Image: lmImage, ImageID: "sha256:img", Labels: labels}},
		images:     images,
	}
	fr := &fakeRegistry{digests: map[string]string{lmImage: "sha256:new"}}
	cfg := config.Defaults()
	cfg.LabelMode = mode
	s := &Scanner{Docker: fd, Registry: fr, Classifier: classifier.New(classifier.DefaultConfig()), Config: cfg}
	res, err := s.Scan(context.Background(), false)
	if err != nil || len(res) != 1 {
		t.Fatalf("scan: %v %d", err, len(res))
	}
	return res[0], fr
}

func TestOptIn_UnlabelledContainerIgnored(t *testing.T) {
	r, fr := lmScan(t, config.LabelModeOptIn, nil, nil, true)
	if !r.Skipped || !contains(r.SkipReason, "opt-in") {
		t.Fatalf("unlabelled container must be ignored in opt-in mode: %+v", r)
	}
	if atomic.LoadInt32(&fr.calls) != 0 {
		t.Errorf("ignored container must not hit the registry")
	}
}

func TestOptIn_OperatorEnableTrueManaged(t *testing.T) {
	r, _ := lmScan(t, config.LabelModeOptIn, map[string]string{"bulwark.enable": "true"}, nil, true)
	if r.Skipped {
		t.Fatalf("operator-set enable=true must be managed: %+v", r)
	}
}

func TestOptIn_DefaultModeUnchanged(t *testing.T) {
	for _, mode := range []string{"", config.LabelModeOptOut} {
		r, _ := lmScan(t, mode, nil, nil, true)
		if r.Skipped {
			t.Fatalf("mode %q: unlabelled container must stay managed: %+v", mode, r)
		}
	}
}

func TestOptIn_NilConfigIsOptOut(t *testing.T) {
	fd := &fakeDocker{containers: []docker.Container{{ID: "c1", Name: "sonarr", Image: lmImage}}}
	s := newScanner(t, fd, &fakeRegistry{}, nil)
	res, _ := s.Scan(context.Background(), false)
	if res[0].Skipped {
		t.Fatalf("nil config must behave as opt-out: %+v", res[0])
	}
}

func TestOptIn_ImageBakedEnableDoesNotOptIn(t *testing.T) {
	baked := map[string]string{"bulwark.enable": "true"}
	r, _ := lmScan(t, config.LabelModeOptIn, baked, baked, true)
	if !r.Skipped || !contains(r.SkipReason, "opt-in") {
		t.Fatalf("a publisher-baked enable=true must not opt the container in: %+v", r)
	}
}

func TestOptIn_UnverifiableLabelIgnored(t *testing.T) {
	// Image cannot be inspected: the label's source is unknown, so it cannot opt in.
	r, _ := lmScan(t, config.LabelModeOptIn, map[string]string{"bulwark.enable": "true"}, nil, false)
	if !r.Skipped {
		t.Fatalf("unverifiable enable=true must not opt in: %+v", r)
	}
}

func TestOptIn_BadEnableValueDoesNotOptIn(t *testing.T) {
	r, _ := lmScan(t, config.LabelModeOptIn, map[string]string{"bulwark.enable": "maybe"}, nil, true)
	if !r.Skipped {
		t.Fatalf("unparseable enable must not opt in: %+v", r)
	}
}

func TestOptIn_EnableFalseStillIgnored(t *testing.T) {
	r, _ := lmScan(t, config.LabelModeOptIn, map[string]string{"bulwark.enable": "false"}, nil, true)
	if !r.Skipped {
		t.Fatalf("enable=false must be ignored: %+v", r)
	}
}

func TestMonitorOnly_ScannedAndFlagged(t *testing.T) {
	r, _ := lmScan(t, "", map[string]string{"bulwark.monitor-only": "true"}, nil, true)
	if r.Skipped || !r.MonitorOnly || r.Assessment == nil {
		t.Fatalf("monitor-only must still be scanned and flagged: %+v", r)
	}
	if len(r.LabelProblems) != 0 {
		t.Errorf("unexpected problems: %v", r.LabelProblems)
	}
	if !contains(r.Assessment.Rationale, "MONITOR-ONLY") {
		t.Errorf("rationale should say monitor-only: %q", r.Assessment.Rationale)
	}
}

func TestMonitorOnly_BakedIntoImageHolds(t *testing.T) {
	baked := map[string]string{"bulwark.monitor-only": "true"}
	r, _ := lmScan(t, "", baked, baked, true)
	if r.MonitorOnly {
		t.Fatal("baked label must not be honoured as the operator's")
	}
	if len(r.LabelProblems) == 0 {
		t.Fatal("dropping a baked monitor-only must hold the container, not apply it")
	}
}

func TestMonitorOnly_InvalidValueHolds(t *testing.T) {
	r, _ := lmScan(t, "", map[string]string{"bulwark.monitor-only": "sometimes"}, nil, true)
	if len(r.LabelProblems) == 0 {
		t.Fatal("invalid monitor-only value must hold the container")
	}
}

func TestMonitorOnly_UnverifiableHolds(t *testing.T) {
	r, _ := lmScan(t, "", map[string]string{"bulwark.monitor-only": "true"}, nil, false)
	if len(r.LabelProblems) == 0 {
		t.Fatal("monitor-only on an uninspectable image must hold")
	}
}

func TestDependsOnLabel_RecordedOnResult(t *testing.T) {
	r, _ := lmScan(t, "", map[string]string{"bulwark.depends-on": "db, cache"}, nil, true)
	if len(r.Dependencies) != 2 || r.Dependencies[0] != "db" || r.Dependencies[1] != "cache" {
		t.Fatalf("dependencies = %v", r.Dependencies)
	}
}

func lmResult(project, service, name string, deps ...string) Result {
	labels := map[string]string{}
	if project != "" {
		labels["com.docker.compose.project"] = project
		labels["com.docker.compose.service"] = service
	}
	return Result{Container: docker.Container{Name: name, Labels: labels}, Dependencies: deps}
}

func TestSortByDependencies_ExplicitLabelOrdersCompose(t *testing.T) {
	in := []Result{
		lmResult("demo", "web", "demo-web-1", "api"),
		lmResult("demo", "api", "demo-api-1", "demo-db-1"), // by container name
		lmResult("demo", "db", "demo-db-1"),
	}
	got := SortByDependencies(in, nil)
	if !equalNames(got, []string{"demo-db-1", "demo-api-1", "demo-web-1"}) {
		t.Fatalf("order = %v", names(got))
	}
}

func TestSortByDependencies_ExplicitLabelOrdersStandalone(t *testing.T) {
	in := []Result{
		lmResult("", "", "app", "db"),
		lmResult("", "", "db"),
		lmResult("", "", "other"),
	}
	got := SortByDependencies(in, nil)
	if !equalNames(got, []string{"db", "app", "other"}) {
		t.Fatalf("order = %v", names(got))
	}
}

func TestSortByDependencies_StandalonePassthroughWithoutLabels(t *testing.T) {
	in := []Result{lmResult("", "", "b"), lmResult("", "", "a")}
	if got := SortByDependencies(in, nil); !equalNames(got, []string{"b", "a"}) {
		t.Fatalf("order = %v", names(got))
	}
}

func TestSortByDependencies_ExplicitUnknownAndCycleTolerated(t *testing.T) {
	in := []Result{
		lmResult("", "", "a", "ghost", "b"),
		lmResult("", "", "b", "a"),
	}
	got := SortByDependencies(in, nil)
	if len(got) != 2 {
		t.Fatalf("lost results: %v", names(got))
	}
}

func TestSortByDependencies_ComposeLabelIgnoresContainerNames(t *testing.T) {
	// compose depends_on names services only: "db" must not match a container
	// that merely happens to be called db.
	web := stackResult("demo", "web", "db:service_started:true")
	other := stackResult("demo", "database", "")
	other.Container.Name = "db"
	got := SortByDependencies([]Result{web, other}, nil)
	if !equalNames(got, []string{"web", "db"}) {
		t.Fatalf("order = %v", names(got))
	}
}
