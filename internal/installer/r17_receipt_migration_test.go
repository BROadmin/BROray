package installer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
)

// Only this test ELF recognizes the private helper environment.
func r17ReceiptChild() {
	mode := os.Getenv("BRORAY_RECEIPT_TEST_MODE")
	if mode == "" || len(os.Args) != 2 || os.Args[1] != "capabilities" {
		return
	}
	switch mode {
	case "legacy":
		fmt.Fprintln(os.Stderr, "usage: broray")
		os.Exit(2)
	case "abi0":
		fmt.Println(`{"operationReceiptsABI":0}`)
	case "abi1":
		fmt.Println(`{"operationReceiptsABI":1}`)
	case "future":
		fmt.Println(`{"operationReceiptsABI":2}`)
	case "duplicate":
		fmt.Println(`{"operationReceiptsABI":0,"operationReceiptsABI":1}`)
	case "missing":
		fmt.Println(`{}`)
	case "malformed":
		fmt.Println(`{"operationReceiptsABI":`)
	case "overflow":
		fmt.Print(strings.Repeat("x", 2048))
	case "hang":
		time.Sleep(10 * time.Second)
	case "failure":
		os.Exit(7)
	default:
		os.Exit(8)
	}
	os.Exit(0)
}

func receiptMigrationRoot(t *testing.T) platform.Root {
	t.Helper()
	r := platform.Root{Dir: t.TempDir()}
	if err := r.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return r
}
func receiptMigrationELF(t *testing.T) (string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "broray")
	if err = os.WriteFile(p, raw, 0700); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, sum
}
func TestR17ReceiptMigrationCapabilities(t *testing.T) {
	path, sum := receiptMigrationELF(t)
	for _, mode := range []string{"legacy", "abi0", "abi1", "future", "duplicate", "missing", "malformed", "overflow", "hang", "failure"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("BRORAY_RECEIPT_TEST_MODE", mode)
			start := time.Now()
			abi, err := readReceiptABI(path, sum)
			if mode == "legacy" || mode == "abi0" || mode == "abi1" {
				want := 0
				if mode == "abi1" {
					want = 1
				}
				if err != nil || abi != want {
					t.Fatal(abi, err)
				}
			} else if err == nil {
				t.Fatal("ambiguous capabilities accepted", abi)
			}
			if time.Since(start) > 6*time.Second {
				t.Fatal("capability timeout not bounded")
			}
		})
	}
}
func TestR17ReceiptMigrationNeverRecreatesABI1Proof(t *testing.T) {
	path, sum := receiptMigrationELF(t)
	for _, mode := range []string{"legacy", "abi0", "abi1"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("BRORAY_RECEIPT_TEST_MODE", mode)
			root := receiptMigrationRoot(t)
			p, err := planReceiptMigration(root, path, sum)
			if mode == "abi1" {
				if err == nil {
					t.Fatal("lost ABI1 receipts authorized for recreation")
				}
				if _, e := os.Lstat(filepath.Join(root.State(), queuereceipts.File)); !os.IsNotExist(e) {
					t.Fatal(e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Lstat(filepath.Join(root.State(), queuereceipts.File)); !os.IsNotExist(err) {
				t.Fatal("planning wrote proof", err)
			}
			if err = p.initialize(); err != nil {
				t.Fatal(err)
			}
			proof, err := queuereceipts.Inspect(root)
			if err != nil || !proof.Exists {
				t.Fatal(proof, err)
			}
			if err = p.initialize(); err != nil {
				t.Fatal("confirmed initialization not idempotent", err)
			}
		})
	}
}
func TestR17ReceiptMigrationSnapshotAndAttestedELF(t *testing.T) {
	path, sum := receiptMigrationELF(t)
	t.Setenv("BRORAY_RECEIPT_TEST_MODE", "legacy")
	for _, kind := range []string{"partial", "changed-after-plan", "parent-swap", "wrong-sha", "script", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := receiptMigrationRoot(t)
			switch kind {
			case "partial":
				p := filepath.Join(root.Config(), queuereceipts.Marker)
				if err := os.WriteFile(p, []byte("unconfirmed"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := planReceiptMigration(root, path, sum); err == nil {
					t.Fatal("partial proof accepted")
				}
				return
			case "wrong-sha":
				if _, err := planReceiptMigration(root, path, strings.Repeat("0", 64)); err == nil {
					t.Fatal("wrong executable accepted")
				}
				return
			case "script":
				p := filepath.Join(t.TempDir(), "broray")
				if err := os.WriteFile(p, []byte("#!/bin/sh\necho usage: broray >&2\nexit 2\n"), 0700); err != nil {
					t.Fatal(err)
				}
				s, _ := fileSHA256(p)
				if _, err := planReceiptMigration(root, p, s); err == nil {
					t.Fatal("script mistaken for attested release ELF")
				}
				return
			case "symlink":
				p := filepath.Join(t.TempDir(), "broray")
				if err := os.Symlink(path, p); err != nil {
					t.Fatal(err)
				}
				if _, err := planReceiptMigration(root, p, sum); err == nil {
					t.Fatal("symlink accepted")
				}
				return
			}
			p, err := planReceiptMigration(root, path, sum)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "parent-swap" {
				if err = os.Rename(root.State(), root.State()+".original"); err != nil {
					t.Fatal(err)
				}
				if err = os.Mkdir(root.State(), 0700); err != nil {
					t.Fatal(err)
				}
			} else if err = queuereceipts.InitializeFresh(root); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(root.Config(), queuereceipts.Marker))
			if err = p.initialize(); err == nil {
				t.Fatal("changed snapshot accepted")
			}
			after, _ := os.ReadFile(filepath.Join(root.Config(), queuereceipts.Marker))
			if string(before) != string(after) {
				t.Fatal("foreign proof overwritten")
			}
		})
	}
}
func TestR17ReceiptMigrationPreservesExistingProof(t *testing.T) {
	root := receiptMigrationRoot(t)
	if err := queuereceipts.InitializeFresh(root); err != nil {
		t.Fatal(err)
	}
	p, err := planReceiptMigration(root, "/not-executed", "wrong")
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(p.proof)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.initialize(); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(p.proof)
	if string(before) != string(after) {
		t.Fatal("existing proof changed")
	}
}
