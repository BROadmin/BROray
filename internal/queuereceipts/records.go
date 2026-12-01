package queuereceipts

import (
	"bytes"
	"encoding/json"
	"time"
)

// RequestRecord is the persisted queue wire record. Keeping its shape here
// lets the installer attest receipts without starting a queue or any area.
type RequestRecord struct {
	RequestID   string
	Nonce       string
	Action      string
	Target      string
	Source      string
	Context     string
	InputHash   string
	Priority    int
	Seq         int64
	State       string
	Stage       string
	OperationID string
	WaitReason  string
	Message     string
	ErrorCode   string
	SubmittedAt time.Time
	FinishedAt  time.Time
}

func supported(action string) bool {
	switch action {
	case "servers:reserve-mode", "servers:reserve-select", "servers:reserve-switch", "servers:dpi-profile", "subscriptions:remove-source", "subscriptions:refresh", "subscriptions:apply-profile":
		return true
	}
	return false
}
func ValidatePayload(raw []byte, identity string) error {
	var payload struct {
		Schema   int    `json:"schemaVersion"`
		Identity string `json:"identity"`
		Entries  []struct {
			Request          RequestRecord `json:"request"`
			Nonces           []string      `json:"nonces"`
			RecoveryResolved bool          `json:"recoveryResolved,omitempty"`
		} `json:"entries"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&payload) != nil || payload.Schema != ABI || payload.Identity != identity || len(payload.Entries) > MaxEntries {
		return ErrProof
	}
	aliases := map[string]bool{}
	for _, entry := range payload.Entries {
		r := entry.Request
		if r.Source != "USER" || !supported(r.Action) || !noncePattern.MatchString(r.Nonce) || r.RequestID != "q-"+r.Nonce || r.Seq < 1 || len(r.Context) > 65536 || r.InputHash != digest([]byte(r.Action+"\n"+r.Target+"\n"+r.Source+"\n"+r.Context)) || len(entry.Nonces) == 0 || len(entry.Nonces) > 4096 {
			return ErrProof
		}
		switch r.State {
		case "queued", "running", "completed", "failed", "cancelled":
		default:
			return ErrProof
		}
		original := false
		for _, n := range entry.Nonces {
			if !noncePattern.MatchString(n) || aliases[n] {
				return ErrProof
			}
			aliases[n] = true
			original = original || n == r.Nonce
		}
		if !original {
			return ErrProof
		}
	}
	return nil
}
