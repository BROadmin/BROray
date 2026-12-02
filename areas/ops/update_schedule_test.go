package ops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/update"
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

func TestUpdateScheduleCheckOnlyAndInstallAdmission(t *testing.T) {
	a := testArea(t)
	installLayout(t, a, app.Version)
	channel := newTestChannel(t, a)
	t.Cleanup(update.TrustExtra(update.TrustedKey{Name: "schedule-ops-fixture", PublicKey: channel.key.Public().Encode(), Channels: []string{"stable"}}))
	channel.config("stable", "file://"+filepath.Join(channel.dir, "manifest.json"))
	channel.publish(func(m *update.Manifest) { m.Channel = "stable" }, app.Version, newer)
	f := &fakeSpawn{lines: []string{ev(update.Event{Event: "result", Source: "launcher", OK: update.Bool(false), State: "rolled-back", Code: "UPDATE_HEALTH_FAILED"})}}
	a.updater.spawn = f.spawn
	ctx := a.d.Ctx
	s, err := update.ReadSchedule(a.d.Root)
	if err != nil {
		t.Fatal(err)
	}
	a.updateScheduleCycle(ctx)
	if run := a.readScheduleRun(s.Revision); run.Reason != "" || len(f.args) != 0 {
		t.Fatalf("default off performed work: %+v, %v", run, f.args)
	}
	s, err = update.SaveSchedule(a.d.Root, s.Revision, update.ScheduleSettings{Mode: update.ScheduleCheck})
	if err != nil {
		t.Fatal(err)
	}
	a.updateScheduleCycle(ctx)
	if run := a.readScheduleRun(s.Revision); run.Reason != "available" || run.Check.Latest != newer || len(f.args) != 0 {
		t.Fatalf("check-only did not report available without spawning: %+v, %v", run, f.args)
	}
	if _, exists, _ := a.checkCache(); exists {
		t.Fatal("scheduled check changed the manual confirmation")
	}
	s, err = update.SaveSchedule(a.d.Root, s.Revision, update.ScheduleSettings{Mode: update.ScheduleInstall, WindowStart: "01:00", WindowEnd: "02:00"})
	if err != nil {
		t.Fatal(err)
	}
	civil := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	a.updater.clock = func(context.Context) (time.Time, error) { return civil, nil }
	a.updateScheduleCycle(ctx)
	if run := a.readScheduleRun(s.Revision); run.Reason != "waiting-for-window" || len(f.args) != 0 {
		t.Fatalf("accepted end boundary: %+v, %v", run, f.args)
	}
	civil = civil.Add(-10 * time.Minute)
	release, ok := a.d.Lock.TryAcquire("test", "routes:apply", "")
	if !ok {
		t.Fatal("test fence")
	}
	a.updateScheduleCycle(ctx)
	release()
	if run := a.readScheduleRun(s.Revision); run.Reason != update.ErrBusy || len(f.args) != 0 {
		t.Fatalf("did not defer for the existing fence: %+v, %v", run, f.args)
	}
	a.updateScheduleCycle(ctx)
	run := a.readScheduleRun(s.Revision)
	if len(f.args) != 1 || run.OperationID == "" || run.Reason != "started" || !slices.Equal(f.args[0], []string{
		"launcher", "apply", "--channel", "stable", "--version", newer, "--expected-manifest-sha256", run.Check.ManifestSHA256,
		"--scheduled-revision", s.Revision, "--scheduled-day", "2026-12-01", "--operation-id", run.OperationID,
	}) {
		t.Fatalf("admission mismatch: %+v, %v", run, f.args)
	}
	a.updateScheduleCycle(ctx)
	if len(f.args) != 1 {
		t.Fatalf("relaunched the same operation while it was draining: %v", f.args)
	}
	terminal := pollStatus(t, func(s map[string]any) bool { return s["running"] == false })
	if terminal["state"] != "error" || terminal["stage"] != "rolled-back" || a.d.Lock.Busy() {
		t.Fatalf("scheduled launcher did not settle its rollback: %v", terminal)
	}
}

func TestUpdateScheduleSkipsSameReleaseInOpenWindow(t *testing.T) {
	for _, tc := range []struct {
		current, target string
		updateAvailable bool
	}{
		{current: "3.5.11", target: "3.5.11"},
		{current: "3.5.11-r8", target: "3.5.11-r9", updateAvailable: true},
	} {
		t.Run(tc.current, func(t *testing.T) {
			originalVersion := app.Version
			app.Version = tc.current
			t.Cleanup(func() { app.Version = originalVersion })
			a := testArea(t)
			installLayout(t, a, tc.current)
			channel := newTestChannel(t, a)
			t.Cleanup(update.TrustExtra(update.TrustedKey{Name: "schedule-revision-fixture", PublicKey: channel.key.Public().Encode(), Channels: []string{"stable"}}))
			channel.config("stable", "file://"+filepath.Join(channel.dir, "manifest.json"))
			channel.publish(func(m *update.Manifest) { m.Channel = "stable" }, tc.target)
			spawn := &fakeSpawn{}
			a.updater.spawn = spawn.spawn
			a.updater.clock = func(context.Context) (time.Time, error) {
				return time.Date(2026, 12, 2, 1, 30, 0, 0, time.UTC), nil
			}
			settings, err := update.ReadSchedule(a.d.Root)
			if err != nil {
				t.Fatal(err)
			}
			settings, err = update.SaveSchedule(a.d.Root, settings.Revision, update.ScheduleSettings{
				Mode: update.ScheduleInstall, WindowStart: "01:00", WindowEnd: "02:00",
			})
			if err != nil {
				t.Fatal(err)
			}
			a.updateScheduleCycle(a.d.Ctx)
			run := a.readScheduleRun(settings.Revision)
			if run.Reason != "no-new-release" || run.Check.Latest != tc.target ||
				run.Check.ManifestSHA256 == "" || run.Check.UpdateAvailable != tc.updateAvailable ||
				run.OperationID != "" || len(spawn.args) != 0 {
				t.Fatalf("same release must be skipped before launcher admission: %+v, %v", run, spawn.args)
			}
		})
	}
}

func TestUpdateScheduleRefusesAliasedSettingsStorage(t *testing.T) {
	a := testArea(t)
	const endpoint = "/api/broray/update-schedule.cgi"
	before := call(t, "GET", endpoint, "", nil)
	foreign := filepath.Join(t.TempDir(), "foreign.json")
	settingsPath := filepath.Join(a.d.Root.Config(), "update-schedule.v1.json")
	if err := os.Symlink(foreign, settingsPath); err != nil {
		t.Fatal(err)
	}
	if got := call(t, "GET", endpoint, "", nil); got.Code != 503 || errCode(got) != "UPDATE_SCHEDULE_UNCONFIRMED" {
		t.Fatalf("linked schedule treated as empty: %d %s", got.Code, got.Raw)
	}
	data, _ := json.Marshal(map[string]any{"mode": "check", "windowStart": "", "windowEnd": "", "expectedRevision": before.Body["revision"]})
	if got := call(t, "POST", endpoint, string(data), brorayHdr); got.Code != 503 || errCode(got) != "UPDATE_SCHEDULE_UNCONFIRMED" {
		t.Fatalf("linked schedule was accepted: %d %s", got.Code, got.Raw)
	}
	if target, err := os.Readlink(settingsPath); err != nil || target != foreign {
		t.Fatalf("linked settings replaced: %q, %v", target, err)
	}
	if _, err := os.Stat(foreign); !os.IsNotExist(err) {
		t.Fatalf("linked target became visible: %v", err)
	}
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	bad := `{"schemaVersion":1,"mode":"off","mode":"install","windowStart":"02:00","windowEnd":"03:00","revision":"` + strings.Repeat("a", 64) + `"}`
	if err := os.WriteFile(settingsPath, []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if got := call(t, "GET", endpoint, "", nil); got.Code != 503 || errCode(got) != "UPDATE_SCHEDULE_UNCONFIRMED" {
		t.Fatalf("duplicate fields were accepted: %d %s", got.Code, got.Raw)
	}
}
