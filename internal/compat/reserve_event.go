package compat

import (
	"regexp"
	"time"
)

const reserveObservation = "reserve_observation"

var reserveEventServer = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)

// ReserveEvent describes one observed outcome from a single operation.
type ReserveEvent struct {
	Kind        string `json:"kind"`
	Outcome     string `json:"outcome"`
	Reason      string `json:"reason,omitempty"`
	ServerID    string `json:"serverId,omitempty"`
	At          string `json:"at"`
	OperationID string `json:"operationId"`
}

func (e ReserveEvent) valid() bool {
	if e.ServerID != "" && !reserveEventServer.MatchString(e.ServerID) {
		return false
	}
	switch e.Kind {
	case "automatic":
		return e.ServerID != "" && enumHas(e.Outcome, "switched", "restored", "configuration-restored") &&
			enumHas(e.Reason, "active-failed", "auto-choice", "roster-recovered", "primary-recovered")
	case "wan":
		return e.Outcome == "paused" && e.Reason == "wan-unavailable" && e.ServerID != ""
	case "deferred":
		return e.Outcome == "waiting" && e.Reason == "no-ready-backup" && e.ServerID != ""
	case "manual":
		return e.Outcome == "selected" && e.Reason == "" && e.ServerID != ""
	case "recovery":
		return e.Outcome == "completed" && e.Reason == "" && e.ServerID == ""
	}
	return false
}

// RecordReserveEvent is called after the domain outcome has been verified.
func (o *Operation) RecordReserveEvent(kind, outcome, reason, server string) {
	e := ReserveEvent{Kind: kind, Outcome: outcome, Reason: reason, ServerID: server}
	if !e.valid() {
		return
	}
	result := "success"
	if outcome == "restored" || outcome == "configuration-restored" {
		result = "failure"
	}
	o.c.journal.append(o, reserveObservation, result, "", &e)
}

func readReserveEvent(ev map[string]any) *ReserveEvent {
	raw, _ := ev["reserve"].(map[string]any)
	str := func(m map[string]any, key string) string { s, _ := m[key].(string); return s }
	e := &ReserveEvent{Kind: str(raw, "kind"), Outcome: str(raw, "outcome"), Reason: str(raw, "reason"),
		ServerID: str(raw, "serverId"), At: str(ev, "timestamp"), OperationID: str(ev, "operationId")}
	if _, err := time.Parse(time.RFC3339, e.At); err != nil || PublicOperationID(e.OperationID) == nil || !e.valid() {
		return nil
	}
	return e
}

// LastReserveEvent projects the last observation loaded from the journal.
// A later gap can hide a newer observation, so it blocks the projection.
func (j *Journal) LastReserveEvent() *ReserveEvent {
	j.mu.Lock()
	defer j.mu.Unlock()
	if asInt64(j.lastReserve["sequence"]) <= j.gap {
		return nil
	}
	return readReserveEvent(j.lastReserve)
}
