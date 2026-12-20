package installer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplace3514Continuity(t *testing.T) {
	for _, tc := range []string{"interrupted", "rollback-retry", "rollback-foreign-init", "commit-missing", "commit-changed", "commit-link", "commit-directory", "cleanup-missing", "cleanup-changed", "cleanup-link", "cleanup-directory"} {
		t.Run(tc, func(t *testing.T) {
			runReplacementCase(t, tc)
		})
	}
}

func runReplacementCase(t *testing.T, tc string) {
	root, _ := fixture(t)
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	write := func(p, s string) { t.Helper(); check(os.WriteFile(p, []byte(s), 0755)) }
	expect := func(p, v string) {
		t.Helper()
		b, e := os.ReadFile(p)
		check(e)
		if string(b) != v {
			t.Fatal("unexpected contents", filepath.Base(p))
		}
	}
	absent := func(p string) {
		t.Helper()
		if _, e := os.Lstat(p); !os.IsNotExist(e) {
			t.Fatal("unexpected file", filepath.Base(p))
		}
	}
	const ver = "3.5.14"
	const link = "versions/" + ver
	dir := filepath.Join(root.Versions(), ver)
	check(os.Mkdir(dir, 0700))
	check(os.Symlink(link, root.Current()))
	cur := filepath.Join(dir, "broray")
	old, stage := cur+".old", cur+".new"
	init := renderInitScript(root)
	write(InitScript(), init)
	write(cur, "r1")
	write(stage, "r2")
	h1, e := fileSHA256(cur)
	check(e)
	h2, e := fileSHA256(stage)
	check(e)
	j := &Journal{
		OperationID: "replace-test", Operation: "reinstall", Mode: "replace",
		From: ver, To: ver, PreviousTarget: link, NewTarget: link,
		PreviousSHA256: h1, StagedSHA256: h2,
		InitBackup: filepath.Join(root.UpdateState(), "S24broray.prev"),
	}
	check(j.set(root, JSwitching))
	if tc == "interrupted" {
		check(os.Rename(cur, old))
	} else {
		check(switchForward(root, j))
		expect(cur, "r2")
		expect(old, "r1")
		expect(j.InitBackup, init)
	}
	if tc == "interrupted" || tc == "rollback-retry" {
		check(switchBack(root, j))
		check(switchBack(root, j))
		expect(cur, "r1")
		absent(stage)
		absent(old)
		absent(j.InitBackup)
		expect(InitScript(), init)
		write(stage, "r2")
		check(switchForward(root, j))
		check(j.set(root, JStarted))
		check(commit(root, j))
		expect(cur, "r2")
		absent(old)
		absent(j.InitBackup)
		expect(InitScript(), init)
		expect(filepath.Join(root.Data(), "owner-data.txt"), "SENTINEL")
		return
	}
	if tc == "rollback-foreign-init" {
		write(InitScript(), "owner-change")
		err := switchBack(root, j)
		if err == nil {
			t.Error("accepted rollback over changed init")
		}
		expect(InitScript(), "owner-change")
		expect(cur, "r2")
		expect(old, "r1")
		expect(j.InitBackup, init)
		return
	}
	check(j.set(root, JStarted))
	if strings.HasPrefix(tc, "process-") {
		testReplacementProcess(t, tc, root, j)
		return
	}
	if tc == "cleanup-legacy" {
		j.StagedSHA256 = ""
	}
	cleanup := strings.HasPrefix(tc, "cleanup-")
	if cleanup {
		check(j.set(root, JCommitted))
	}
	switch tc {
	case "commit-init", "cleanup-init":
		write(InitScript(), "owner-change")
	case "cleanup-legacy":
		// Retain both copies until the installed build can be proven.
	case "commit-missing", "cleanup-missing":
		check(os.Remove(cur))
	case "commit-changed", "cleanup-changed":
		write(cur, "unexpected")
	case "commit-link", "cleanup-link":
		check(os.Remove(root.Current()))
		check(os.Symlink("versions/other", root.Current()))
	case "commit-directory", "cleanup-directory":
		check(os.Rename(dir, dir+"-moved"))
		check(os.Symlink(dir+"-moved", dir))
	}
	if cleanup {
		_, e = cleanupCommitted(root, j)
		if e != nil {
			_, e = cleanupCommitted(root, j)
		}
	} else {
		e = commit(root, j)
	}
	if e == nil {
		t.Error("accepted changed deployment")
	}
	saved, err := LoadJournal(root)
	check(err)
	if !cleanup && saved.State != JStarted {
		t.Error("advanced to committed")
	}
	if cleanup && saved.State != JCommitted {
		t.Error("changed durable state")
	}
	expect(old, "r1")
	expect(j.InitBackup, init)
	if strings.HasSuffix(tc, "-init") {
		expect(InitScript(), "owner-change")
	}
}
