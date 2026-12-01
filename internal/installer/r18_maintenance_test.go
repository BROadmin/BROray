package installer

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR18MaintenanceBootJournal(t *testing.T) {
	for _, step := range []string{"before-exchange", "after-exchange", "after-backup", "foreign-current", "symlink-journal"} {
		t.Run(step, func(t *testing.T) {
			root, _ := fixture(t)
			const version = "3.5.10"
			const target = "versions/" + version
			dir := filepath.Join(root.Versions(), version)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, root.Current()); err != nil {
				t.Fatal(err)
			}
			write := func(name, data string) string {
				t.Helper()
				file := filepath.Join(dir, name)
				if err := os.WriteFile(file, []byte(data), 0700); err != nil {
					t.Fatal(err)
				}
				digest, err := fileSHA256(file)
				if err != nil {
					t.Fatal(err)
				}
				return digest
			}
			backupName := "broray.old"
			if step == "after-exchange" {
				backupName = "broray.new"
			}
			prev := write(backupName, "old-image")
			staged := write("broray", "new-image")
			if step == "before-exchange" {
				if err := os.Rename(filepath.Join(dir, "broray"), filepath.Join(dir, "broray.new")); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(dir, backupName), filepath.Join(dir, "broray")); err != nil {
					t.Fatal(err)
				}
			}
			if step == "foreign-current" {
				write("broray", "unrelated")
			}
			nonce := strings.Repeat("a", 32)
			journal := map[string]any{
				"schemaVersion": 1, "operationId": "recovery-" + nonce,
				"operation": "reinstall", "mode": "replace", "from": version, "to": version,
				"previousTarget": target, "newTarget": target, "previousSha256": prev, "stagedSha256": staged,
				"state":       "switching",
				"maintenance": map[string]string{"planHash": strings.Repeat("b", 64), "nonce": nonce, "revision": "r18fixture"},
			}
			if err := platform.WriteJSONAtomic(root.UpdateJournal(), journal, 0600); err != nil {
				t.Fatal(err)
			}
			file := root.UpdateJournal()
			if step == "symlink-journal" {
				if err := os.Rename(file, file+".foreign"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(file+".foreign", file); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := Recover(ApplyOptions{Root: root})
			current, readErr := os.ReadFile(filepath.Join(dir, "broray"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if step == "foreign-current" || step == "symlink-journal" {
				got, readErr := os.ReadFile(file)
				want := "unrelated"
				if step == "symlink-journal" {
					want = "new-image"
				}
				if err == nil || string(current) != want || readErr != nil || !bytes.Equal(raw, got) {
					t.Fatal("foreign executable or journal accepted or changed", outcome, err, readErr)
				}
				return
			}
			if step == "before-exchange" {
				if err != nil || string(current) != "old-image" || string(outcome) != "rolled-back" {
					t.Fatal("pre-exchange restart changed the current build", outcome, err, string(current))
				}
				return
			}
			record, readErr := LoadJournal(root)
			if err != nil || readErr != nil || string(outcome) != "maintenance-ready" ||
				record.State != "maintenance-ready" || record.Terminal() || string(current) != "new-image" {
				t.Fatal("interrupted maintenance reinstallation did not retain the new build and nonterminal update journal",
					outcome, err, readErr, string(current), record)
			}
			if backup, err := os.ReadFile(filepath.Join(dir, "broray.old")); err != nil || string(backup) != "old-image" {
				t.Fatal("interrupted maintenance lost the previous copy", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "broray.new")); !os.IsNotExist(err) {
				t.Fatal("temporary path should have been finalized as backup", err)
			}
			if got, err := Recover(ApplyOptions{Root: root}); err != nil || got != RecoverMaintenanceReady {
				t.Fatal("maintenance-ready must stay nonterminal when observed again", got, err)
			}
		})
	}
}

func TestR18MaintenanceExchangePreservesBothImages(t *testing.T) {
	root, _ := fixture(t)
	dir := filepath.Join(root.Versions(), "3.5.10")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("versions/3.5.10", root.Current()); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "broray")
	staged := filepath.Join(dir, "broray.new")
	for path, content := range map[string]string{old: "previous", staged: "staged"} {
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	prevSHA, err := fileSHA256(old)
	if err != nil {
		t.Fatal(err)
	}
	stagedSHA, err := fileSHA256(staged)
	if err != nil {
		t.Fatal(err)
	}
	j := &Journal{NewTarget: "versions/3.5.10", PreviousSHA256: prevSHA, StagedSHA256: stagedSHA}
	if err := exchangeMaintenanceBinary(root, j); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{old: "staged", staged: "previous"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Fatalf("exchange changed %s: %q, %v", filepath.Base(path), got, err)
		}
	}
}
