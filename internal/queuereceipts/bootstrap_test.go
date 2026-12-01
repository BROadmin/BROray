package queuereceipts

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func fresh(t *testing.T) platform.Root {
	t.Helper()
	r := platform.Root{Dir: t.TempDir()}
	if err := r.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return r
}
func TestR17BootstrapOnlyExplicitAndIdempotent(t *testing.T) {
	root := fresh(t)
	proof, err := Inspect(root)
	if err != nil || proof.Exists {
		t.Fatal(proof, err)
	}
	if _, err = os.Lstat(filepath.Join(root.State(), File)); !os.IsNotExist(err) {
		t.Fatal("inspect initialized proof", err)
	}
	if err = proof.Initialize(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(root.State(), File))
	if err != nil {
		t.Fatal(err)
	}
	if err = InitializeFresh(root); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(root.State(), File))
	if string(before) != string(after) {
		t.Fatal("repeat bootstrap replaced receipt ledger")
	}
	if err = proof.Unchanged(); err != nil {
		t.Fatal(err)
	}
}
func TestR17BootstrapRefusesChangedOrPartialProof(t *testing.T) {
	for _, kind := range []string{"missing-marker", "missing-ledger", "malformed", "wrong-digest", "inode", "parent", "symlink", "planned-parent-swap", "planned-file-created"} {
		t.Run(kind, func(t *testing.T) {
			root := fresh(t)
			p, err := Inspect(root)
			if err != nil {
				t.Fatal(err)
			}
			file, marker := filepath.Join(root.State(), File), filepath.Join(root.Config(), Marker)
			if kind == "planned-parent-swap" {
				if err = os.Rename(root.State(), root.State()+".original"); err != nil {
					t.Fatal(err)
				}
				if err = os.Mkdir(root.State(), 0700); err != nil {
					t.Fatal(err)
				}
				if err = p.Initialize(); err == nil {
					t.Fatal("replaced planned parent accepted")
				}
				return
			}
			if kind == "planned-file-created" {
				if err = os.WriteFile(file, []byte("foreign"), 0600); err != nil {
					t.Fatal(err)
				}
				if err = p.Initialize(); err == nil {
					t.Fatal("foreign object overwritten")
				}
				raw, _ := os.ReadFile(file)
				if string(raw) != "foreign" {
					t.Fatal("foreign object lost")
				}
				return
			}
			if err = p.Initialize(); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing-marker":
				err = os.Rename(marker, marker+".original")
			case "missing-ledger":
				err = os.Rename(file, file+".original")
			case "malformed":
				err = os.WriteFile(file, []byte("{bad"), 0600)
			case "wrong-digest":
				raw, e := os.ReadFile(marker)
				if e != nil {
					t.Fatal(e)
				}
				m, e := DecodeMarker(raw)
				if e != nil {
					t.Fatal(e)
				}
				m.LedgerSHA256 = digest([]byte("older"))
				// Keep a syntactically valid marker with a different committed digest.
				raw = []byte(`{"schemaVersion":1,"identity":"` + m.Identity + `","ledgerSha256":"` + m.LedgerSHA256 + `"}`)
				err = os.WriteFile(marker, raw, 0600)
			case "inode":
				raw, e := os.ReadFile(file)
				if e != nil {
					t.Fatal(e)
				}
				if err = os.Rename(file, file+".original"); err == nil {
					err = os.WriteFile(file, raw, 0600)
				}
			case "parent":
				if err = os.Rename(root.Config(), root.Config()+".original"); err == nil {
					err = os.Mkdir(root.Config(), 0700)
				}
			case "symlink":
				if err = os.Rename(file, file+".original"); err == nil {
					err = os.Symlink(file+".original", file)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = p.Unchanged(); err == nil {
				t.Fatal("proof drift accepted")
			}
			if kind == "inode" {
				return
			} // a fresh process can attest the valid new inode.
			if err = InitializeFresh(root); err == nil {
				t.Fatal("ambiguous proof recreated")
			}
		})
	}
}
