package ops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateScheduleSettingsAreExplicitAndRevisionBound(t *testing.T) {
	a := testArea(t)
	const endpoint = "/api/broray/update-schedule.cgi"
	read := func() resp {
		t.Helper()
		return call(t, "GET", endpoint, "", nil)
	}
	save := func(mode, start, end, revision string, headers map[string]string) resp {
		t.Helper()
		b, _ := json.Marshal(map[string]string{
			"mode": mode, "windowStart": start, "windowEnd": end, "expectedRevision": revision,
		})
		return call(t, "POST", endpoint, string(b), headers)
	}
	first := read()
	initial, _ := first.Body["revision"].(string)
	if first.Code != 200 || first.Body["mode"] != "off" || len(initial) != 64 {
		t.Fatalf("default must be off: %d %s", first.Code, first.Raw)
	}
	if denied := save("install", "02:00", "03:00", initial, nil); denied.Code != 403 {
		t.Fatalf("foreign settings POST was accepted: %d %s", denied.Code, denied.Raw)
	}
	if bad := save("install", "02:00", "02:00", initial, brorayHdr); bad.Code != 400 {
		t.Fatalf("empty window was accepted: %d %s", bad.Code, bad.Raw)
	}
	checked := save("check", "", "", initial, brorayHdr)
	revision, _ := checked.Body["revision"].(string)
	if checked.Code != 200 || checked.Body["mode"] != "check" || len(revision) != 64 || revision == initial {
		t.Fatalf("check-only was not saved: %d %s", checked.Code, checked.Raw)
	}
	if stale := save("install", "02:00", "03:00", initial, brorayHdr); stale.Code != 409 {
		t.Fatalf("stale tab changed the schedule: %d %s", stale.Code, stale.Raw)
	}
	window := save("install", "23:30", "01:15", revision, brorayHdr)
	if window.Code != 200 || window.Body["mode"] != "install" || window.Body["revision"] == revision {
		t.Fatalf("install mode and overnight window were not saved: %d %s", window.Code, window.Raw)
	}
	install(newArea(a.d))
	after := read()
	if after.Code != 200 || after.Body["mode"] != "install" || after.Body["windowStart"] != "23:30" ||
		after.Body["windowEnd"] != "01:15" || after.Body["revision"] != window.Body["revision"] {
		t.Fatalf("schedule did not survive daemon reconstruction: %d %s", after.Code, after.Raw)
	}
}

func TestUpdateScheduleRefusesAliasedSettingsStorage(t *testing.T) {
	a := testArea(t)
	const endpoint = "/api/broray/update-schedule.cgi"
	before := call(t, "GET", endpoint, "", nil)
	foreign := filepath.Join(t.TempDir(), "foreign.json")
	if err := os.Symlink(foreign, a.updateSchedulePath()); err != nil {
		t.Fatal(err)
	}
	if got := call(t, "GET", endpoint, "", nil); got.Code != 503 || errCode(got) != "UPDATE_SCHEDULE_UNCONFIRMED" {
		t.Fatalf("linked schedule treated as empty: %d %s", got.Code, got.Raw)
	}
	data, _ := json.Marshal(map[string]any{"mode": "check", "windowStart": "", "windowEnd": "", "expectedRevision": before.Body["revision"]})
	if got := call(t, "POST", endpoint, string(data), brorayHdr); got.Code != 503 || errCode(got) != "UPDATE_SCHEDULE_UNCONFIRMED" {
		t.Fatalf("linked schedule was accepted: %d %s", got.Code, got.Raw)
	}
	if target, err := os.Readlink(a.updateSchedulePath()); err != nil || target != foreign {
		t.Fatalf("linked settings replaced: %q, %v", target, err)
	}
	if _, err := os.Stat(foreign); !os.IsNotExist(err) {
		t.Fatalf("linked target became visible: %v", err)
	}
	if err := os.Remove(a.updateSchedulePath()); err != nil {
		t.Fatal(err)
	}
	bad := `{"schemaVersion":1,"mode":"off","mode":"install","windowStart":"02:00","windowEnd":"03:00","revision":"` + strings.Repeat("a", 64) + `"}`
	if err := os.WriteFile(a.updateSchedulePath(), []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if got := call(t, "GET", endpoint, "", nil); got.Code != 503 || errCode(got) != "UPDATE_SCHEDULE_UNCONFIRMED" {
		t.Fatalf("duplicate fields were accepted: %d %s", got.Code, got.Raw)
	}
}
