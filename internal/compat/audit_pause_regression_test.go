package compat

import (
	"os"
	"testing"
)

func TestAuditPauseFailureDoesNotChangeLiveAutomation(t *testing.T) {
	d := testDeps(t)
	queue := d.Queue
	path := queue.automationFile()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := queue.SetPaused(true); err == nil {
		t.Fatal("expected a refusal to replace the directory")
	}
	if queue.Paused() {
		t.Fatal("automation changed although durable pause was refused")
	}
	select {
	case <-queue.wake:
		t.Fatal("a rejected action woke the scheduler")
	default:
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := queue.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	reloaded := NewCoordinator(d)
	if !queue.Paused() || !reloaded.Paused() {
		t.Fatal("a successful change must be visible both now and after reload")
	}
}
