package reserve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/BROadmin/broray/internal/platform"
)

// A switch journal can disappear durably before the queue owner is released.
// Retain one small decision witness, never copies of credentials or profiles.
// A new switch has a different random journal ID even after a clock reset.
const switchWitness = "reserve-switch-settled.v1"

func (j *TransactionJournal) switchWitnessImage(id string) (TransactionImage, error) {
	state, err := j.snapshot()
	if err != nil {
		return TransactionImage{}, err
	}
	receipt, err := readTransactionImage(j.dirs[transactionMetadataDir(j.root)], "interface.json", maxTransactionReceiptBytes)
	if err != nil || !receipt.Exists || !transactionHashPattern.MatchString(id) {
		return TransactionImage{}, ErrTransactionUnconfirmed
	}
	raw, err := json.Marshal([]string{id, state.Config.SHA256, state.Active.SHA256, state.Preferences.SHA256, receipt.SHA256})
	return transactionImage(raw), err
}

func (j *TransactionJournal) recordSwitchDecision(owner TransactionImage) error {
	r, err := decodeTransactionRecord(owner.Data)
	if err != nil {
		return err
	}
	if r.Intent.Action != "switch" {
		return nil
	}
	want := r.Previous
	if r.Phase == "committed" {
		want = r.Next
	}
	if err := j.current(want); err != nil {
		return err
	}
	image, err := j.switchWitnessImage(r.ID)
	if err != nil {
		return err
	}
	dir, err := platform.OpenDirNoFollow(j.root.Run())
	if err != nil {
		return err
	}
	defer dir.Close()
	prior, err := readTransactionImage(dir, switchWitness, 512)
	if err != nil {
		return err
	}
	if err := replaceTransactionImage(dir, switchWitness, image, prior, 512); err != nil {
		return err
	}
	if err := j.sameOwner(owner); err != nil {
		return err
	}
	return j.current(want)
}

// Use the same cold exclusions as the journal replayer. Never authorize a
// legacy owner by file age or by an absent journal alone.
func VerifySwitchSettlement(root platform.Root, guard *platform.Lock, id string) error {
	return RecoverSourceProfileTransaction(context.Background(), root, guard, nil, func(r *TransactionRecord, check, _ func() error) error {
		if r != nil || check() != nil {
			return ErrTransactionUnconfirmed
		}
		dir, err := platform.OpenDirNoFollow(root.Run())
		if err != nil {
			return err
		}
		defer dir.Close()
		got, err := readTransactionImage(dir, switchWitness, 512)
		if err != nil || !got.Exists {
			return ErrTransactionUnconfirmed
		}
		j, err := OpenTransactionJournal(root)
		if err != nil {
			return err
		}
		defer j.Close()
		want, err := j.switchWitnessImage(id)
		if err != nil || !want.equal(got) {
			return ErrTransactionUnconfirmed
		}
		return check()
	})
}

// Only the subscription service may associate a nested disable with a
// particular outer operation. The digest covers both images and the intent.
type sourceDisableKey struct{}
type sourceDisable struct {
	binding string
	publish func(TransactionRecord) error
}

func WithSourceDisable(ctx context.Context, binding string, publish func(TransactionRecord) error) context.Context {
	return context.WithValue(ctx, sourceDisableKey{}, sourceDisable{binding, publish})
}

func disableDigest(r TransactionRecord, binding string) string {
	r.Phase = "prepared"
	r.Intent.Authority = ""
	raw, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("source-disable/v1\x00"+binding+"\x00"), raw...))
	return hex.EncodeToString(sum[:])
}

func MatchesSourceDisable(r TransactionRecord, binding string) bool {
	return transactionHashPattern.MatchString(binding) && (r.Intent.Action == "disable" || r.Intent.Action == "exit-switch") &&
		r.Intent.Authority != "" && r.Intent.Authority == disableDigest(r, binding)
}
