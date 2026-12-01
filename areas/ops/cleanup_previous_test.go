package ops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
)

func TestCleanupPreviousVersionRequiresOptInAndCommittedJournal(t *testing.T) {
	a := testArea(t)
	root := a.d.Root
	addVersion := func(version string) string {
		t.Helper()
		path := filepath.Join(root.Versions(), version)
		binary := []byte("owned fixture " + version)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "broray"), binary, 0700); err != nil {
			t.Fatal(err)
		}
		return compat.SHA256Hex(binary)
	}
	const old, current = "3.5.10", "3.5.11"
	oldSHA, currentSHA := addVersion(old), addVersion(current)
	if err := os.Symlink("versions/"+current, root.Current()); err != nil {
		t.Fatal(err)
	}
	j := installer.Journal{SchemaVersion: 1, OperationID: "update-fixture", Operation: "update", Mode: "switch", State: installer.JCommitted,
		From: old, To: current, PreviousTarget: "versions/" + old, NewTarget: "versions/" + current, PreviousSHA256: oldSHA, StagedSHA256: currentSHA,
		OwnedVersions: []installer.OwnedVersion{{Version: old, SHA256: oldSHA}, {Version: current, SHA256: currentSHA}}}
	writeJournal := func() {
		t.Helper()
		if err := compat.WriteJSON(root.UpdateJournal(), j); err != nil {
			t.Fatal(err)
		}
	}
	writeJournal()
	const preview = "/api/broray/cleanup-plan.cgi"
	if normal := call(t, "POST", preview, cleanupTempOnly, brorayHdr); normal.Code != 200 || strings.Contains(normal.Raw, "versions/"+old) {
		t.Fatalf("default plan included the previous version: %d %s", normal.Code, normal.Raw)
	}
	plan := func() string {
		t.Helper()
		r := call(t, "POST", preview, `{"temp":false,"backups":false,"routeBackups":false,"logs":false,"previousVersion":true}`, brorayHdr)
		if r.Code != 200 || data(r)["candidateCount"] != float64(1) || !strings.Contains(r.Raw, `"category":"previousVersion"`) ||
			!strings.Contains(r.Raw, "versions/"+old) || strings.Contains(r.Raw, "versions/"+current) {
			t.Fatalf("opt-in plan did not identify precisely the owned previous version: %d %s", r.Code, r.Raw)
		}
		return data(r)["token"].(string)
	}
	confirm := func(token string) resp {
		return call(t, "POST", "/api/broray/cleanup.cgi", `{"token":"`+token+`"}`, brorayHdr)
	}
	token := plan()
	j.State = installer.JPrepared
	writeJournal()
	if refused := confirm(token); refused.Code != 409 || errCode(refused) != "CLEANUP_PLAN_CHANGED" {
		t.Fatalf("journal changed but cleanup was not stopped: %d %s", refused.Code, refused.Raw)
	}
	if _, err := os.Stat(filepath.Join(root.Versions(), old, "broray")); err != nil {
		t.Fatalf("previous version was removed before safe confirmation: %v", err)
	}
	j.State = installer.JCommitted
	writeJournal()
	token = plan()
	j.OperationID = "update-later-fixture"
	writeJournal()
	if refused := confirm(token); refused.Code != 409 || errCode(refused) != "CLEANUP_PLAN_CHANGED" {
		t.Fatalf("a new journal with the same directory candidates was not detected: %d %s", refused.Code, refused.Raw)
	}
	token = plan()
	l, err := platform.TryLock(root.LauncherLock())
	if err != nil {
		t.Fatal(err)
	}
	refused := confirm(token)
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if refused.Code != 409 || errCode(refused) != "CLEANUP_OPERATION_BUSY" {
		t.Fatalf("direct launcher did not block cleanup: %d %s", refused.Code, refused.Raw)
	}
	if done := confirm(token); done.Code != 200 || data(done)["deletedCount"] != float64(1) {
		t.Fatalf("confirmed previous version was not removed: %d %s", done.Code, done.Raw)
	}
	if _, err := os.Stat(filepath.Join(root.Versions(), old)); !os.IsNotExist(err) {
		t.Fatalf("previous directory still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root.Current(), "broray")); err != nil {
		t.Fatalf("current binary was affected: %v", err)
	}
}
