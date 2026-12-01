package compat

import (
	"errors"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR3511AutomationDirectorySyncUnconfirmed(t *testing.T) {
	d := testDeps(t)
	queue := d.Queue
	failure := errors.New("fixture: directory sync refused")
	write := func(path string, value any) error {
		if err := WriteJSON(path, value); err != nil {
			t.Fatal(err)
		}
		return &platform.AtomicDirectorySyncError{Err: failure}
	}
	err := queue.setPaused(false, write, func(string) error { return failure })
	var queueErr *QueueError
	if !errors.As(err, &queueErr) || queueErr.Code != "AUTOMATION_SAVE_UNCONFIRMED" || !queue.Paused() {
		t.Fatalf("unconfirmed disk write: paused=%t err=%v", queue.Paused(), err)
	}
	select {
	case <-queue.wake:
		t.Fatal("unconfirmed write woke work")
	default:
	}
	var observed automationRecord
	if err := ReadJSON(queue.automationFile(), &observed); err != nil || observed.Paused == nil || *observed.Paused {
		t.Fatalf("fixture must leave the new value visible: %+v %v", observed, err)
	}
	if reloaded := NewCoordinator(d); reloaded.Paused() {
		t.Fatal("restart did not adopt the successfully verified disk value")
	}
	if err := queue.setPaused(true, write, platform.SyncDir); err != nil || !queue.Paused() || !NewCoordinator(d).Paused() {
		t.Fatalf("successful retry did not persist the pause: %v", err)
	}
	select {
	case <-queue.wake:
	default:
		t.Fatal("confirmed persistence did not wake the coordinator")
	}
}
