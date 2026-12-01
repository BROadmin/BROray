package servers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/queuereceipts"
)

func TestR17LostReceiptProofVisibleAcrossStatusProducers(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.d.Root.State(), queuereceipts.File)
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	raw, err := e.s.reserveStatus()
	if err != nil {
		t.Fatal(err)
	}
	status := raw.(map[string]any)
	if status["recoveryRequired"] != true || status["transactionRecoveryAvailable"] != false || !strings.Contains(fmt.Sprint(status), "RESERVE_RECEIPTS_UNCONFIRMED") {
		t.Fatal("reserve status hid missing proof", status)
	}
	summary, err := e.s.summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if summary["reserveRecovery"].(map[string]any)["required"] != true {
		t.Fatal("home hides missing proof", summary)
	}
	snapshot := e.d.Queue.Snapshot()
	if snapshot["complete"] != false || !strings.Contains(fmt.Sprint(snapshot), "RESERVE_RECEIPTS_UNCONFIRMED") {
		t.Fatal("operations disagree", snapshot)
	}
	recovery, err := e.d.Queue.EmergencyRecover(nil)
	if err == nil || recovery["ok"] != false || recovery["result"] != "reserve_receipts_unconfirmed" {
		t.Fatal("unproved recovery falsely succeeded", recovery, err)
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("status or recovery recreated missing proof", err)
	}
}
