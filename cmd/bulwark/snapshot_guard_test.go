package main

import (
	"strings"
	"testing"

	"github.com/ranklancer/bulwark/internal/config"
	"github.com/ranklancer/bulwark/internal/snapshot"
)

// useFakeSnapshotRunner swaps the CLI runner for a FakeRunner reporting every
// tool as available (or not) and restores it on cleanup.
func useFakeSnapshotRunner(t *testing.T, available bool) *snapshot.FakeRunner {
	t.Helper()
	fr := snapshot.NewFakeRunner()
	for _, tool := range []string{"zfs", "btrfs", "restic"} {
		fr.SetAvailable(tool, available)
	}
	prev := snapshotCLIRunner
	snapshotCLIRunner = fr
	t.Cleanup(func() { snapshotCLIRunner = prev })
	return fr
}

func TestEnforceSnapshotApply_UnimplementedBackendsFailStartup(t *testing.T) {
	useFakeSnapshotRunner(t, true)
	for _, name := range []string{"lvm", "volume", "bogus"} {
		cfg := &config.Config{}
		cfg.Snapshots.Backend = name
		// allow_apply_without_backend must NOT paper over a broken backend.
		cfg.Snapshots.AllowApplyWithoutBackend = true
		b, err := enforceSnapshotApply(true, cfg, nil, discardLogger())
		if err == nil || b != nil {
			t.Fatalf("backend %q with --apply must fail startup, got %v, %v", name, b, err)
		}
		if !strings.Contains(err.Error(), "not implemented") || strings.Contains(err.Error(), "lvm/") {
			t.Errorf("backend %q: unexpected error text: %v", name, err)
		}
	}
}

func TestEnforceSnapshotApply_ToolMissingFailsStartup(t *testing.T) {
	useFakeSnapshotRunner(t, false)
	for _, name := range []string{"zfs", "btrfs"} {
		cfg := &config.Config{}
		cfg.Snapshots.Backend = name
		_, err := enforceSnapshotApply(true, cfg, nil, discardLogger())
		if err == nil {
			t.Fatalf("backend %s with the tool missing must fail startup", name)
		}
		if !strings.Contains(err.Error(), "`"+name+"` command was not found") {
			t.Errorf("error should name the missing tool, got %v", err)
		}
	}
}

func TestEnforceSnapshotApply_ResticMisconfiguredFailsStartup(t *testing.T) {
	useFakeSnapshotRunner(t, true)
	cfg := &config.Config{}
	cfg.Snapshots.Backend = "restic"
	_, err := enforceSnapshotApply(true, cfg, nil, discardLogger())
	if err == nil || !strings.Contains(err.Error(), "restic") {
		t.Fatalf("restic without repository/password_file must fail startup, got %v", err)
	}
	cfg.Snapshots.Restic.Repository = "/srv/restic-repo"
	cfg.Snapshots.Restic.PasswordFile = "/run/secrets/restic-pw"
	b, err := enforceSnapshotApply(true, cfg, nil, discardLogger())
	if err != nil || b == nil || b.Name() != "restic" {
		t.Fatalf("configured restic must build, got %v, %v", b, err)
	}
}

func TestEnforceSnapshotApply_ProxmoxMisconfiguredFailsStartup(t *testing.T) {
	cfg := &config.Config{}
	cfg.Snapshots.Backend = "proxmox"
	if _, err := enforceSnapshotApply(true, cfg, nil, discardLogger()); err == nil {
		t.Fatal("proxmox with empty settings must fail startup")
	}
}

func TestBuildSnapshotBackend_ObservationalStaysWarnAndNil(t *testing.T) {
	cfg := &config.Config{}
	cfg.Snapshots.Backend = "lvm"
	if b := buildSnapshotBackend(cfg, nil, discardLogger()); b != nil {
		t.Fatalf("observational builder must warn and return nil, got %v", b)
	}
}
