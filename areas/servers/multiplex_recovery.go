package servers

import (
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/internal/xrayimport"
)

// DecodeStoredRecord supplies the same effective record to manual reads,
// subscription matching and refresh. Leave the file and rollback image intact.
// Only re-import the complete source, never its reduced validation projection.
func DecodeStoredRecord(raw []byte) (Record, bool) {
	rec, ok := decodeObject(raw)
	if !ok || rec == nil {
		return nil, false
	}
	if rec["network"] != "unavailable" || get(rec, "importProfile", "format") != "xray" || get(rec, "importProfile", "node", "settings", "multiplex") == nil {
		return rec, true
	}
	if _, err := strictjson.Decode(raw); err != nil || !keysSubset(rec, "schemaVersion", "id", "name", "source", "protocol", "address", "port", "network", "security", "importProfile", "importWarnings", "serverDescription", "sourceFormat") || Validate(rec, "stored source") != nil {
		return rec, true
	}
	node, _ := get(rec, "importProfile", "node").(map[string]any)
	inputs, err := xrayimport.ConvertOutbound(map[string]any{}, node, 1, false, serverImportChecks())
	if err != nil || len(inputs) != 1 || inputs[0].Rejected || inputs[0].UnavailableSource != nil {
		return rec, true
	}
	source, _ := rec["source"].(map[string]any)
	fresh, parseErr := parseXrayImportInput(inputs[0], asString(rec["id"]), source)
	if parseErr != nil || fresh["protocol"] != rec["protocol"] || fresh["address"] != rec["address"] || !jsonEq(fresh["port"], rec["port"]) {
		return rec, true
	}
	for _, key := range []string{"name", "serverDescription", "sourceFormat"} {
		if has(rec, key) {
			fresh[key] = rec[key]
		}
	}
	if warnings, ok := rec["importWarnings"].([]any); ok {
		for _, v := range warnings {
			if s, ok := v.(string); ok && s != importedProfileUnavailable && s != implicitXDriveMuxWarning {
				addNativeImportWarning(fresh, s)
			}
		}
	}
	if Validate(fresh, "recovered source") != nil {
		return rec, true
	}
	return fresh, true
}
