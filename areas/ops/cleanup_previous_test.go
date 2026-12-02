package ops

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

func TestPreviousCleanupHoldExecutable(t *testing.T) {
	if os.Getenv("BRORAY_TEST_PREVIOUS_EXECUTABLE") != "fixture" {
		return
	}
	fmt.Println("cleanup-executable-ready")
	time.Sleep(15 * time.Second)
}

func TestCleanupPreviousVersionRejectsLateExecution(t *testing.T) {
	a := testArea(t)
	const rel = "versions/3.5.10"
	path := filepath.Join(a.d.Root.Dir, rel)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(path, "broray")
	if err := os.WriteFile(binary, raw, 0700); err != nil {
		t.Fatal(err)
	}
	var candidates []cleanupLine
	a.candidate(&candidates, "previousVersion", path)
	if len(candidates) != 1 {
		t.Fatalf("test fixture not planned: %v", candidates)
	}
	// Start the exact inode after the candidate was pinned and before unlink.
	cmd := exec.Command(binary, "-test.run=^TestPreviousCleanupHoldExecutable$")
	cmd.Env = append(os.Environ(), "BRORAY_TEST_PREVIOUS_EXECUTABLE=fixture")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	ready := make(chan string, 1)
	go func() {
		scan := bufio.NewScanner(out)
		_ = scan.Scan()
		ready <- scan.Text()
	}()
	select {
	case msg := <-ready:
		if msg != "cleanup-executable-ready" {
			t.Fatalf("unexpected child response: %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("could not establish execution of the previous inode")
	}
	if err := a.removeCleanup(candidates[0]); !errors.Is(err, unix.ETXTBSY) {
		t.Fatalf("cleanup did not establish executable exclusion after preview: %v", err)
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("previous executable was affected: %v", err)
	}
}

func TestCleanupPreviousVersionRequiresOptInAndCommittedJournal(t *testing.T) {
	testCleanupPreviousVersion(t, false, false)
}

func TestCleanupPreviousVersionReportsSplitVolume(t *testing.T) {
	testCleanupPreviousVersion(t, true, false)
}

func TestCleanupPreviousVersionSurvivesReinstallJournal(t *testing.T) {
	testCleanupPreviousVersion(t, false, true)
}

func testCleanupPreviousVersion(t *testing.T, splitVolume, reinstalled bool) {
	t.Helper()
	a := testArea(t)
	root := a.d.Root
	if splitVolume {
		if err := unix.Mount("tmpfs", root.Versions(), "tmpfs", unix.MS_NODEV, "size=8m"); err != nil {
			if errors.Is(err, unix.EPERM) {
				t.Skipf("mount test requires a private Linux VM: %v", err)
			}
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := unix.Unmount(root.Versions(), 0); err != nil {
				t.Error(err)
			}
		})
	}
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
	if reinstalled {
		j.OperationID, j.Operation, j.Mode = "reinstall-fixture", "reinstall", "replace"
		j.From, j.PreviousTarget, j.PreviousSHA256 = current, j.NewTarget, currentSHA
		j.PreviousRelease = &installer.OwnedVersion{Version: old, SHA256: oldSHA}
	}
	writeJournal := func() {
		t.Helper()
		if err := compat.WriteJSON(root.UpdateJournal(), j); err != nil {
			t.Fatal(err)
		}
	}
	writeJournal()
	const preview = "/api/broray/cleanup-plan.cgi"
	const optIn = `{"temp":false,"backups":false,"routeBackups":false,"logs":false,"previousVersion":true}`
	if normal := call(t, "POST", preview, cleanupTempOnly, brorayHdr); normal.Code != 200 || strings.Contains(normal.Raw, "versions/"+old) {
		t.Fatalf("default plan included the previous version: %d %s", normal.Code, normal.Raw)
	}
	plan := func() string {
		t.Helper()
		r := call(t, "POST", preview, optIn, brorayHdr)
		if r.Code != 200 || data(r)["candidateCount"] != float64(1) || !strings.Contains(r.Raw, `"category":"previousVersion"`) ||
			!strings.Contains(r.Raw, "versions/"+old) || strings.Contains(r.Raw, "versions/"+current) {
			t.Fatalf("opt-in plan did not identify precisely the owned previous version: %d %s", r.Code, r.Raw)
		}
		return data(r)["token"].(string)
	}
	confirm := func(token string) resp {
		return call(t, "POST", "/api/broray/cleanup.cgi", `{"token":"`+token+`"}`, brorayHdr)
	}
	if splitVolume {
		previousPath := filepath.Join(root.Versions(), old)
		mirror := t.TempDir()
		if err := os.WriteFile(filepath.Join(mirror, "broray"), []byte("owned fixture "+old), 0700); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mount(mirror, previousPath, "", unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
		mounted := call(t, "POST", preview, optIn, brorayHdr)
		if err := unix.Unmount(previousPath, 0); err != nil {
			t.Fatal(err)
		}
		if mounted.Code != 200 || data(mounted)["candidateCount"] != float64(0) {
			t.Fatalf("mounted previous slot was eligible despite matching bytes: %d %s", mounted.Code, mounted.Raw)
		}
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
	for _, lockPath := range []string{root.LauncherLock(), root.InstallerLock()} {
		l, err := platform.TryLock(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		refused := confirm(token)
		if err := l.Release(); err != nil {
			t.Fatal(err)
		}
		if refused.Code != 409 || errCode(refused) != "CLEANUP_OPERATION_BUSY" {
			t.Fatalf("%s did not block cleanup: %d %s", filepath.Base(lockPath), refused.Code, refused.Raw)
		}
	}
	done := confirm(token)
	if done.Code != 200 || data(done)["deletedCount"] != float64(1) {
		t.Fatalf("confirmed previous version was not removed: %d %s", done.Code, done.Raw)
	}
	measured, hasSeparate := data(done)["previousVersionAvailableChangeBytes"]
	if hasSeparate != splitVolume || splitVolume && measured != float64(os.Getpagesize()) {
		t.Fatalf("invalid measured volume delta: %d %s", done.Code, done.Raw)
	}
	if _, err := os.Stat(filepath.Join(root.Versions(), old)); !os.IsNotExist(err) {
		t.Fatalf("previous directory still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root.Current(), "broray")); err != nil {
		t.Fatalf("current binary was affected: %v", err)
	}
}
