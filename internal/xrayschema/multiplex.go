package xrayschema

import (
	"encoding/json"
	"maps"
	"strconv"
)

// ClassifyImport accepts settings.multiplex only if the existing client model
// can express it exactly. Classify still validates historical private envelopes
// with their original projection. Never strip other reasons for quarantine.
func ClassifyImport(input map[string]any) (*Assessment, error) {
	original, err := Classify(input)
	if err != nil || len(original.Reasons) != 1 || original.Reasons[0] != (Reason{"unknown-extension", "Xray.settings.<extension>"}) {
		return original, err
	}
	out := original.Source.Fields
	if out["protocol"] != "vless" && out["protocol"] != "vmess" {
		return original, nil
	}
	settings := objectValue(out["settings"])
	modern := objectValue(settings["multiplex"])
	if modern == nil {
		return original, nil
	}
	mux, ok := compatibleMux(modern)
	if !ok {
		return original, nil
	}
	if legacy, exists := out["mux"]; exists {
		m := objectValue(legacy)
		if !sameMux(m, mux) {
			return original, nil
		}
		mux = m
	}
	normalized := maps.Clone(out)
	normalized["mux"] = mux
	settings = maps.Clone(settings)
	delete(settings, "multiplex")
	normalized["settings"] = settings
	checked, err := Classify(normalized)
	if err != nil || len(checked.Reasons) != 0 {
		return original, nil
	}
	return checked, nil
}

// Xray 26.12.22 NormalizeConfig defaults reuse to 1024 and leaves a
// zero-sized TCP pool off. Legacy mux with zero concurrency would enable
// eight TCP connections instead. Never substitute that default for XUDP-only.
func compatibleMux(modern map[string]any) (map[string]any, bool) {
	mux := map[string]any{"enabled": true}
	for key, value := range modern {
		switch key {
		case "maxInnerConns", "xudpMaxInnerConns":
			n, ok := value.(json.Number)
			if !ok {
				return nil, false
			}
			limit, err := strconv.ParseInt(string(n), 10, 16)
			if err != nil || limit < 0 {
				return nil, false
			}
			if limit > 0 {
				field := "concurrency"
				if key == "xudpMaxInnerConns" {
					field = "xudpConcurrency"
				}
				mux[field] = n
			}
		case "xudpProxyUDP443":
			switch value {
			case "", "reject":
			case "allow", "skip":
				mux[key] = value
			default:
				return nil, false
			}
		case "maxReuseTimes", "xudpMaxReuseTimes":
			if value != json.Number("0") && value != json.Number("1024") {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	if mux["concurrency"] == nil {
		if mux["xudpConcurrency"] != nil {
			return nil, false
		}
		return map[string]any{"enabled": false}, true
	}
	return mux, true
}

func sameMux(old, modern map[string]any) bool {
	if old == nil || old["enabled"] != modern["enabled"] {
		return false
	}
	if old["enabled"] == false {
		return true
	}
	tcp := old["concurrency"]
	if tcp == nil || tcp == json.Number("0") {
		tcp = json.Number("8")
	}
	udp := old["xudpConcurrency"]
	if udp == json.Number("0") {
		udp = nil
	}
	policy := old["xudpProxyUDP443"]
	if policy == "" || policy == "reject" {
		policy = nil
	}
	return tcp == modern["concurrency"] && udp == modern["xudpConcurrency"] && policy == modern["xudpProxyUDP443"]
}
