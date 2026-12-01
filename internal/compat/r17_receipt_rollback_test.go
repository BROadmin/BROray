package compat
import (
 "os"
 "path/filepath"
 "testing"
)
func TestR17PreviousLedgerSnapshotCannotEraseAdmission(t *testing.T){
 d:=testDeps(t)
 path:=filepath.Join(d.Root.State(),reserveReceiptsFile)
 empty,err:=os.ReadFile(path);if err!=nil{t.Fatal(err)}
 d.Queue.Define(ActionSpec{Name:ReserveModeAction})
 nonce:=RandHex(16)
 if _,_,err=d.Queue.Submit(ReserveModeAction,ReserveOperationTarget,"USER","bound",nonce);err!=nil{t.Fatal(err)}
 // This is valid old JSON/checksum from the same root, not random corruption.
 if err=os.WriteFile(path,empty,0600);err!=nil{t.Fatal(err)}
 q:=NewCoordinator(d);q.Define(ActionSpec{Name:ReserveModeAction})
 if !q.ReserveReceiptsRecoveryRequired(){t.Fatal("checksum-valid old ledger erased durable admission without diagnostic")}
 if _,_,err=q.Submit(ReserveModeAction,ReserveOperationTarget,"USER","bound",nonce);err==nil{t.Fatal("old nonce admitted again")}
 after,err:=os.ReadFile(path);if err!=nil||string(after)!=string(empty){t.Fatal("foreign snapshot overwritten",err)}
}
