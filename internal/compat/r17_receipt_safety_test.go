package compat

import (
	"os"
	"path/filepath"
	"testing"
)

func receiptFixture(t *testing.T) (*Deps, *Request) {
	t.Helper()
	d := testDeps(t)
	d.Queue.Define(ActionSpec{Name: ReserveModeAction, Type: "server_operation", Priority: map[string]int{"USER": 1}})
	r, _, err := d.Queue.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "bound-intent", RandHex(16))
	if err != nil {
		t.Fatal(err)
	}
	return d, r
}

func TestR17UnfinishedNonceBecomesReceiptAfterRestart(t *testing.T) {
	d, r := receiptFixture(t)
	alias := RandHex(16)
	if _, coalesced, err := d.Queue.Submit(r.Action, r.Target, r.Source, r.Context, alias); err != nil || !coalesced {
		t.Fatal(err, coalesced)
	}
	q := NewCoordinator(d)
	q.Define(ActionSpec{Name: r.Action})
	for _, nonce := range []string{r.Nonce, alias} {
		loaded, ok := q.Lookup(nonce)
		if !ok || loaded.RequestID != r.RequestID || loaded.State != "failed" || loaded.ErrorCode != reserveOutcomeUnknown || loaded.Message == "" {
			t.Fatal("unfinished admission lost", loaded, ok)
		}
		duplicate, coalesced, err := q.Submit(r.Action, r.Target, r.Source, r.Context, nonce)
		if err != nil || duplicate.RequestID != r.RequestID || coalesced != (nonce != r.Nonce) {
			t.Fatal(err, coalesced)
		}
		if _, _, err = q.Submit(r.Action, r.Target, r.Source, "different-intent", nonce); err == nil {
			t.Fatal("nonce mismatch admitted")
		}
	}
	if len(q.live) != 0 {
		t.Fatal("orphan admission was requeued")
	}
}

func TestR17ReceiptProofDriftRefusesWithoutOverwrite(t *testing.T) {
	for _, kind := range []string{"missing-file", "missing-marker", "corrupt", "file-inode", "marker-inode", "symlink", "state-parent", "config-parent"} {
		t.Run(kind, func(t *testing.T) {
			d, _ := receiptFixture(t)
			path := filepath.Join(d.Root.State(), reserveReceiptsFile)
			marker := filepath.Join(d.Root.Config(), reserveReceiptsMarker)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing-file":
				err = os.Rename(path, path+".original")
			case "missing-marker":
				err = os.Rename(marker, marker+".original")
			case "corrupt":
				err = os.WriteFile(path, []byte("{bad"), 0600)
			case "file-inode":
				err = os.Rename(path, path+".original")
				if err == nil {
					err = os.WriteFile(path, original, 0600)
				}
			case "marker-inode":
				var b []byte
				b, err = os.ReadFile(marker)
				if err == nil {
					err = os.Rename(marker, marker+".original")
				}
				if err == nil {
					err = os.WriteFile(marker, b, 0600)
				}
			case "symlink":
				err = os.Rename(path, path+".original")
				if err == nil {
					err = os.Symlink(path+".original", path)
				}
			case "state-parent", "config-parent":
				dir := filepath.Dir(path)
				if kind == "config-parent" {
					dir = filepath.Dir(marker)
				}
				err = os.Rename(dir, dir+".original")
				if err == nil {
					err = os.Mkdir(dir, 0700)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, readErr := os.ReadFile(path)
			if _, _, err = d.Queue.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "new", RandHex(16)); err == nil {
				t.Fatal("changed proof admitted mutation")
			}
			if !d.Queue.ReserveReceiptsRecoveryRequired() {
				t.Fatal("proof problem hidden")
			}
			after, afterErr := os.ReadFile(path)
			if (readErr == nil) != (afterErr == nil) || string(before) != string(after) {
				t.Fatal("foreign or absent proof overwritten")
			}
			if d.Lock.Busy() {
				t.Fatal("receipt failure invented a domain owner")
			}
			// An independent domain keeps its own queue and ownership contract.
			d.Queue.Define(ActionSpec{Name: "fixture:independent"})
			if _, _, err = d.Queue.Submit("fixture:independent", "x", "USER", "", RandHex(16)); err != nil {
				t.Fatal("unrelated domain blocked", err)
			}
		})
	}
}

func TestR17MissingInitializedReceiptCannotBootstrapOnRestart(t *testing.T) {
	for _, name := range []string{reserveReceiptsFile, reserveReceiptsMarker} {
		t.Run(name, func(t *testing.T) {
			d, _ := receiptFixture(t)
			directory := d.Root.State()
			if name == reserveReceiptsMarker {
				directory = d.Root.Config()
			}
			path := filepath.Join(directory, name)
			if err := os.Rename(path, path+".original"); err != nil {
				t.Fatal(err)
			}
			q := NewCoordinator(d)
			q.Define(ActionSpec{Name: ReserveModeAction})
			if !q.ReserveReceiptsRecoveryRequired() {
				t.Fatal("missing initialized proof accepted")
			}
			if _, _, err := q.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "", RandHex(16)); err == nil {
				t.Fatal("missing proof recreated")
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("missing proof was recreated", err)
			}
		})
	}
}

func TestR17BothMissingProofsCannotBootstrapFromAdmission(t *testing.T) {
	d, _ := receiptFixture(t)
	paths := []string{filepath.Join(d.Root.State(), reserveReceiptsFile), filepath.Join(d.Root.Config(), reserveReceiptsMarker)}
	for _, path := range paths {
		if err := os.Rename(path, path+".original"); err != nil {
			t.Fatal(err)
		}
	}
	q := NewCoordinator(d)
	q.Define(ActionSpec{Name: ReserveModeAction})
	if !q.ReserveReceiptsRecoveryRequired() {
		t.Fatal("both missing proofs treated as a fresh root")
	}
	if _, _, err := q.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "", RandHex(16)); err == nil {
		t.Fatal("HTTP admission initialized empty proof")
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("missing proof recreated", path, err)
		}
	}
}

func TestR17ReceiptCompletionRetentionKeepsNewestResult(t *testing.T) {
	d, r := receiptFixture(t)
	s := d.Queue.reserveReceipts
	for i := 0; i < receiptLimit; i++ {
		nonce := RandHex(16)
		other := &Request{RequestID: "q-" + nonce, Nonce: nonce, Action: r.Action, Target: r.Target, Source: r.Source, Context: "done", State: "completed", Seq: int64(i + 2)}
		other.InputHash = SHA256Hex([]byte(other.Action + "\n" + other.Target + "\n" + other.Source + "\n" + other.Context))
		s.rows = append(s.rows, other)
		s.aliases[nonce] = other
	}
	live := d.Queue.byNonce[r.Nonce]
	live.State = "completed"
	if err := s.remember(live, live.Nonce); err != nil {
		t.Fatal(err)
	}
	q := NewCoordinator(d)
	if got, ok := q.Lookup(r.Nonce); !ok || got.State != "completed" {
		t.Fatal("newly completed old request evicted", got, ok)
	}
}
