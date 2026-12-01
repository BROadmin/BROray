package compat

import (
	"bytes"
	"os"
	"testing"
)

// An unreadable owner is never evidence that recovery succeeded. In
// particular the API must not say absent while all mutations stay fenced.
func TestR18EmergencyRejectsAmbiguousOwner(t *testing.T) {
	for _, raw := range []string{"{broken", `{"scope":"operations","action":"servers:reserve-mode"}`} {
		t.Run(raw, func(t *testing.T) {
			d := testDeps(t)
			path := d.RunPath("global-operation.json")
			before := []byte(raw)
			if err := os.WriteFile(path, before, 0600); err != nil {
				t.Fatal(err)
			}
			d.Lock = NewGlobalLock(path)
			result, err := d.Queue.EmergencyRecover(nil)
			if err == nil || result["ok"] != false || result["result"] != "AMBIGUOUS" || result["retryable"] != false {
				t.Errorf("ambiguous owner reported recovered: result=%v err=%v", result, err)
			}
			if !d.Lock.Busy() || !d.Lock.Ambiguous() {
				t.Error("ambiguous owner lost protection")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("recovery altered original evidence", err)
			}
		})
	}
}

func TestR18OperationsSnapshotReportsAmbiguousOwner(t *testing.T) {
	d := testDeps(t)
	if err := os.WriteFile(d.RunPath("global-operation.json"), []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	d.Lock = NewGlobalLock(d.RunPath("global-operation.json"))
	status := d.Queue.Snapshot()
	if status["ok"] != false || status["complete"] != false || status["globalFence"] != "ambiguous" {
		t.Fatalf("ambiguous owner concealed: %v", status)
	}
	found := false
	for _, code := range status["errors"].([]string) {
		if code == "OWNER_UNCONFIRMED" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing actionable ownership diagnostic")
	}
}
