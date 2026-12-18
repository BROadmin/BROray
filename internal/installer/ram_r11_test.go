package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestR11SecondCutBeforeRollback(t *testing.T) {
	root, _ := ownedUninstallFixture(t)
	const target = "versions/3.5.0-test"
	bin := filepath.Join(root.Dir, target, "broray")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	stub := []byte(`#!/bin/sh
set -eu
if [ "$1" = ctl ] && [ "$2" = recover ]; then
 echo recovered > "$BRORAY_ROOT/recovery-marker"
 mv "$BRORAY_ROOT/current/broray.old" "$BRORAY_ROOT/current/broray"
else
 [ "$1" = start ] && echo started >> "$BRORAY_ROOT/recovery-marker"
fi
`)
	must(os.Remove(bin))
	must(os.WriteFile(bin+".old", stub, 0755))
	prev, err := fileSHA256(bin + ".old")
	must(err)
	j := Journal{Mode: "replace", Operation: "reinstall", From: "3.5.0-test", To: "3.5.0-test", PreviousTarget: target, NewTarget: target, PreviousSHA256: prev}
	must(j.set(root, JRollingBack))
	out, err := exec.Command("/bin/sh", InitScript(), "start").CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(root.Dir, "recovery-marker"))
	must(err)
	if string(b) != "recovered\nstarted\n" {
		t.Fatal(string(b))
	}
	old := strings.Replace(renderInitScript(root), `  case "$(journal_field state)" in switching|rolling-back) ;; *) return 1 ;; esac`, `  [ "$(journal_field state)" = switching ] || return 1`, 1)
	if !isOwnedInitTemplate(root, []byte(old)) || isOwnedInitTemplate(root, []byte(old+"#changed")) {
		t.Fatal("init template migration")
	}
}

func TestR11RecoverAfterTemporaryInstallerLost(t *testing.T) {
	root, _ := ownedUninstallFixture(t)
	const target = "versions/3.5.0-test"
	bin := filepath.Join(root.Dir, target, "broray")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	prev, err := fileSHA256(bin)
	must(err)
	must(os.WriteFile(bin+".new", []byte("NEW"), 0755))
	hash, err := fileSHA256(bin + ".new")
	must(err)
	j := Journal{Mode: "replace", Operation: "reinstall", From: "3.5.0-test", To: "3.5.0-test", PreviousTarget: target, NewTarget: target, PreviousSHA256: prev, StagedSHA256: hash}
	must(j.set(root, JSwitching))
	must(os.Rename(bin, bin+".old"))
	out, err := Recover(ApplyOptions{Root: root})
	must(err)
	got, err := fileSHA256(bin)
	must(err)
	if got != prev || out != RecoverRolledBack {
		t.Fatal(out, got)
	}
}
