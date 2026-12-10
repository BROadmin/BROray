package compat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/BROadmin/broray/internal/platform"
)

const nativeRouteFailureKeep = 8
const nativeRouteFailureFile = "native-route-failures.json"

func nativeRouteDetails(change, step, outcome string) map[string]any {
	if !enumHas(change, "enable", "disable", "recover", "cancel") ||
		!enumHas(step, "read_record", "check_interface", "read_router", "save_intent", "apply_list", "confirm_interface", "save_record", "remove_list", "confirm_saved_removal", "clear_record") ||
		!enumHas(outcome, "not_attempted", "unconfirmed", "running_present", "running_absent") {
		return nil
	}
	return map[string]any{"change": change, "step": step, "routerOutcome": outcome}
}

// NativeRouteStep attaches only fixed diagnostic values to a failed operation.
func (o *Operation) NativeRouteStep(change, step, outcome string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ActionName == "routes:native-domain" && o.FinishedAt.IsZero() {
		o.nativeRouteDetails = nativeRouteDetails(change, step, outcome)
	}
}

func (j *Journal) loadNativeRouteFailures() {
	path := filepath.Join(j.dir, nativeRouteFailureFile)
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	j.nativeRouteStoreOK = false
	if err != nil || !st.Mode().IsRegular() || st.Size() > nativeRouteFailureKeep*journalRecord {
		return
	}
	b, err := platform.ReadRegularNoFollow(path)
	var records []map[string]any
	if err != nil || len(b) > nativeRouteFailureKeep*journalRecord || json.Unmarshal(b, &records) != nil || len(records) > nativeRouteFailureKeep {
		return
	}
	for _, ev := range records {
		if ev["operationAction"] != "routes:native-domain" || failureReport(ev) == nil || asInt64(ev["sequence"]) <= 0 {
			return
		}
		j.rememberNativeRouteFailure(ev)
	}
	j.nativeRouteStoreOK = true
}

// The journal lock protects both the in-memory ring and its sidecar. Retain the
// original safe event fields and project them again when the report is exported.
func (j *Journal) rememberNativeRouteFailure(ev map[string]any) bool {
	if ev["event"] != "failed" || ev["operationAction"] != "routes:native-domain" ||
		asInt64(ev["sequence"]) <= j.nativeRouteLastSeq || failureReport(ev) == nil {
		return false
	}
	filtered := make(map[string]any)
	for _, key := range []string{"event", "operationAction", "operationId", "operationType", "timestamp", "sequence", "errorCode", "failedPhase", "failureCode", "nativeDomainMismatch", "nativeRouteDetails"} {
		if v, ok := ev[key]; ok {
			filtered[key] = v
		}
	}
	j.nativeRouteLastSeq = asInt64(ev["sequence"])
	j.nativeRouteFailures = append(j.nativeRouteFailures, filtered)
	if len(j.nativeRouteFailures) > nativeRouteFailureKeep {
		j.nativeRouteFailures = j.nativeRouteFailures[len(j.nativeRouteFailures)-nativeRouteFailureKeep:]
	}
	return true
}

func (j *Journal) persistNativeRouteFailures() {
	b, err := json.Marshal(j.nativeRouteFailures)
	j.nativeRouteStoreOK = err == nil && len(b) <= nativeRouteFailureKeep*journalRecord &&
		platform.WriteFileAtomicNoFollow(filepath.Join(j.dir, nativeRouteFailureFile), b, 0o600) == nil
}
