package main

import (
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestScheduledLauncherRefusesNonStableChannel(t *testing.T) {
	root := platform.Root{Dir: t.TempDir()}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := platform.SaveConfig(root, platform.DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	exit := runLauncher(root, []string{"apply", "--channel", "test", "--version", "9.0.0",
		"--expected-manifest-sha256", strings.Repeat("a", 64), "--scheduled-revision", strings.Repeat("b", 64),
		"--scheduled-day", "2026-12-01"})
	if exit != 1 {
		t.Fatalf("expected the scheduled launcher to reject a non-Stable transaction, exit=%d", exit)
	}
}
