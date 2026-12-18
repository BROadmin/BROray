package xray

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	mxray "github.com/BROadmin/broray/modules/xray"
)

func TestR11ChooseCompressedRollback(t *testing.T) {
	h := newHarness(t, true)
	bin := h.d.Root.XrayBinary()
	if err := os.WriteFile(bin, []byte(fakeXray("26.10.31")+"\n#"+string(bytes.Repeat([]byte("a"), 1<<20))), 0755); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("xray")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(append([]byte(fakeXray("26.12.1")+"\n#"), bytes.Repeat([]byte("b"), 1<<20)...)); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	archive := b.Bytes()
	fakeGitHub(t, []fakeRel{{tag: "v26.12.1", published: "2026-12-01T00:00:00Z", archive: archive}})
	h.s.resourceProbe = func() (storageResources, error) {
		return storageResources{FlashFree: installReserve + 512*1024, RAMFree: 96 << 20}, nil
	}
	body, _ := json.Marshal(map[string]any{"tag": "v26.12.1", "currentVersion": "26.10.31", "archiveSha256": fmt.Sprintf("%x", sha256.Sum256(archive)), "allowUntested": true, "allowPrerelease": false, "allowDowngrade": false})
	if r := h.call("POST", "/api/xray/install.cgi", string(body)); r.Status != 202 {
		t.Fatal(r)
	}
	final := h.waitJob()["result"].(map[string]any)
	if final["success"] != true || final["result"].(map[string]any)["storageMode"] != "ram-staging" {
		t.Fatalf("auto plan: %v", final)
	}
	if fileSHA256(bin) != fmt.Sprintf("%x", sha256.Sum256(append([]byte(fakeXray("26.12.1")+"\n#"), bytes.Repeat([]byte("b"), 1<<20)...))) {
		t.Fatal("wrong installed core")
	}
}

func TestR11RestartWithoutRAM(t *testing.T) {
	for _, step := range []string{"staging", "missing", "partial-copy", "partial-restore", "before-commit", "committed", "corrupt", "foreign", "symlink", "wrong-owner"} {
		t.Run(step, func(t *testing.T) {
			h := newHarness(t, true)
			bin := h.d.Root.XrayBinary()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			original, err := os.ReadFile(bin)
			must(err)
			m := maintenanceState{Status: "installing", PreviousVersion: "26.10.31", PreviousStatus: "ready", TargetVersion: "26.12.1", Phase: "switching", Mode: ramStaging, StagingOwned: true, RecoveryOwned: true, BackupPath: rollbackName(bin), BackupSize: int64(len(original)), BackupSHA256: coreSHA256(bin)}
			must(saveCompressed(bin, m, 1<<20))
			want := m.BackupSHA256
			status := "ready"
			if step == "staging" {
				m.Phase = "staging"
			} else {
				must(os.Remove(bin))
			}
			switch step {
			case "partial-copy":
				must(os.WriteFile(bin+".new", []byte("partial"), 0700))
			case "partial-restore":
				must(os.WriteFile(bin+".recover", []byte("partial"), 0755))
			case "missing", "staging":
			default:
				writeBinary(t, bin, m.TargetVersion)
				m.CandidateSHA256 = coreSHA256(bin)
				switch step {
				case "committed":
					m.Status = "ready"
					m.Phase = "committed"
					want = m.CandidateSHA256
				case "before-commit":
				default:
					status = "interrupted"
					switch step {
					case "corrupt":
						must(os.Truncate(m.BackupPath, 16))
					case "foreign":
						writeBinary(t, bin, "26.12.2")
					case "symlink":
						must(os.Remove(m.BackupPath))
						must(os.Symlink(bin, m.BackupPath))
					case "wrong-owner":
						m.RecoveryOwned = false
					}
					want = coreSHA256(bin)
				}
			}
			must(h.s.writeMaintenance(m))
			h.s.recoverInstall()
			got, err := h.s.readMaintenance()
			must(err)
			if got.Status != status || coreSHA256(bin) != want || want == "" {
				t.Fatalf("restart %s: %+v", step, got)
			}
			if status == "ready" && (exists(m.BackupPath) || exists(bin+".recover") || exists(bin+".new")) {
				t.Fatal("stale recovery files")
			}
			if status == "interrupted" && !exists(m.BackupPath) {
				t.Fatal("evidence discarded")
			}
		})
	}
}

func TestR11RejectInsufficientRollback(t *testing.T) {
	h := newHarness(t, true)
	bin := h.d.Root.XrayBinary()
	st, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	m := maintenanceState{Mode: ramStaging, BackupPath: rollbackName(bin), BackupSize: st.Size(), BackupSHA256: coreSHA256(bin)}
	if saveCompressed(bin, m, 1) == nil || coreSHA256(bin) != m.BackupSHA256 {
		t.Fatal("backup exceeded budget or source changed")
	}
	if checkStorage(storageResources{FlashFree: 30 << 20, RAMFree: 72 << 20}, 60<<20, 40<<20, true, false) == nil {
		t.Fatal("reserved old size in RAM instead of candidate")
	}
}

func TestR11PostcommitMismatch(t *testing.T) {
	h := newHarness(t, true)
	bin := h.d.Root.XrayBinary()
	st, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	m := maintenanceState{Status: "ready", Phase: "committed", Mode: ramStaging, BackupPath: rollbackName(bin), BackupSHA256: coreSHA256(bin), BackupSize: st.Size(), CandidateSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("expected")))}
	if err := saveCompressed(bin, m, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := h.s.writeMaintenance(m); err != nil {
		t.Fatal(err)
	}
	writeBinary(t, bin, "26.12.3")
	foreign := coreSHA256(bin)
	h.s.recoverInstall()
	if !h.s.maintenanceBlocksAuto() || !exists(m.BackupPath) || coreSHA256(bin) != foreign {
		t.Fatal("unconfirmed binary after commit")
	}
}

func TestR11CatalogResources(t *testing.T) {
	h := newHarness(t, true)
	bin := h.d.Root.XrayBinary()
	f, err := os.OpenFile(bin, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("\n#" + string(bytes.Repeat([]byte("x"), 1<<20))); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	fakeGitHub(t, []fakeRel{{tag: "v26.10.31", published: "2026-10-31T00:00:00Z", archive: zipWith(t, "26.10.31")}})
	h.s.resourceProbe = func() (storageResources, error) {
		return storageResources{FlashFree: installReserve + 512*1024, RAMFree: 96 << 20}, nil
	}
	r := h.call("POST", "/api/xray/update-check.cgi", "{}")
	if r.Status != 200 {
		t.Fatal(r)
	}
	flash := r.Data["storage"].(map[string]any)
	ram := r.Data["temporaryStorage"].(map[string]any)
	if flash["mode"] != ramStaging || flash["ok"] != true || flash["shortfallBytes"] != float64(0) || ram["reinstallAllowed"] != true || ram["requiredBytes"].(float64) < float64(st.Size()+32<<20) {
		t.Fatal(flash, ram)
	}
}

func TestR11UnexpectedStageDuringRAMPreparation(t *testing.T) {
	h := newHarness(t, true)
	bin := h.d.Root.XrayBinary()
	st, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	m := maintenanceState{Status: "installing", PreviousVersion: "26.10.31", Phase: "staging", Mode: ramStaging, StagingOwned: true, RecoveryOwned: true, BackupPath: rollbackName(bin), BackupSize: st.Size(), BackupSHA256: coreSHA256(bin)}
	if err := h.s.writeMaintenance(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin+".new", []byte("foreign"), 0700); err != nil {
		t.Fatal(err)
	}
	h.s.recoverInstall()
	b, err := os.ReadFile(bin + ".new")
	if err != nil || string(b) != "foreign" || coreSHA256(bin) != m.BackupSHA256 || !h.s.maintenanceBlocksAuto() {
		t.Fatal("unowned file changed")
	}
}
func TestR11InvalidTemporaryArchive(t *testing.T) {
	inst := &mxray.Installer{}
	if _, _, err := inst.ExtractTemporary(context.Background(), nil); err == nil {
		t.Fatal("nil archive accepted")
	}
}
