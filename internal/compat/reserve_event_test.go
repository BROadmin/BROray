package compat

import "testing"

func TestReserveEventRetainsOneOperationAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	journal := NewJournal(dir)
	c := &Coordinator{journal: journal}
	op := c.StartOperation("", "server_operation", ReserveSwitchAction, "RESERVE_MONITOR", "protected", "")
	if seen := journal.LastReserveEvent(); seen != nil {
		t.Fatal("an old operation without typed proof supplied an observation")
	}
	op.RecordReserveEvent("automatic", "switched", "active-failed", "srv-backup")
	first := journal.LastReserveEvent()
	if first == nil || first.OperationID != op.ID || first.ServerID != "srv-backup" || first.Reason != "active-failed" {
		t.Fatalf("switch observation missing or misbound: %+v", first)
	}
	other := c.StartOperation("", "server_operation", ReserveSwitchAction, "RESERVE_MONITOR", "protected", "")
	other.RecordReserveEvent("wan", "switched", "wan-unavailable", "srv-backup")
	other.Phase("checking")
	if got := NewJournal(dir).LastReserveEvent(); got == nil || *got != *first {
		t.Fatalf("restart or unrelated phase changed the saved event: %+v", got)
	}
	other.RecordReserveEvent("wan", "paused", "wan-unavailable", "srv-backup")
	pause := journal.LastReserveEvent()
	if pause == nil || pause.Kind != "wan" || pause.Outcome != "paused" || pause.OperationID != other.ID {
		t.Fatalf("confirmed pause was reported as another transition: %+v", pause)
	}
	manual := c.StartOperation("", "server_operation", ReserveSelectAction, "USER", "protected", "")
	manual.RecordReserveEvent("manual", "selected", "", "srv-primary")
	if got := NewJournal(dir).LastReserveEvent(); got == nil || got.Reason != "" || got.Kind != "manual" || got.ServerID != "srv-primary" {
		t.Fatalf("manual event inherited another operation's cause: %+v", got)
	}
}

func TestReserveEventWithholdsLatestProjectionAcrossJournalGap(t *testing.T) {
	dir := t.TempDir()
	journal := NewJournal(dir)
	c := &Coordinator{journal: journal}
	op := c.StartOperation("", "server_operation", ReserveSwitchAction, "RESERVE_MONITOR", "protected", "")
	op.RecordReserveEvent("automatic", "configuration-restored", "primary-recovered", "srv-backup")
	if got := journal.LastReserveEvent(); got == nil || got.Outcome != "configuration-restored" {
		t.Fatalf("unverified traffic described as restored VPN: %+v", got)
	}
	journal.mu.Lock()
	journal.markGapLocked(journal.seq+1, true)
	journal.mu.Unlock()
	if got := NewJournal(dir).LastReserveEvent(); got != nil {
		t.Fatalf("journal gap preserved a misleading latest event: %+v", got)
	}
}
