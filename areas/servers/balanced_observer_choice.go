package servers

import "github.com/BROadmin/broray/internal/xrayimport"

func manualDualObserverProfile(uri string) map[string]any {
	raw := []byte(uri)
	if !xrayimport.LooksJSON(raw) {
		var ok bool
		raw, ok = xrayimport.DecodeBase64(raw)
		if !ok || !xrayimport.LooksJSON(raw) {
			return nil
		}
	}
	parsed, err := xrayimport.DecodeJSON(raw, 1, serverImportChecks())
	if err != nil || len(parsed.Inputs) != 1 {
		return nil
	}
	profile := parsed.Inputs[0].BalancedProfile
	if !has(profile, "observatory") || !has(profile, "burstObservatory") {
		return nil
	}
	return profile
}

func BalancedProfileWithObserver(profile map[string]any, observer string) (map[string]any, *ParseError) {
	if !in(observer, "observatory", "burstObservatory") || !has(profile, observer) {
		return nil, nativeError("observatory.selection")
	}
	selected := cloneSource(profile)
	for _, key := range []string{"observatory", "burstObservatory"} {
		if key != observer {
			delete(selected, key)
		}
	}
	return selected, nil
}

func parseManualImport(uri, id, observer string) (Record, error) {
	if observer == "" {
		return ParseLink(uri, id, nil)
	}
	profile, err := BalancedProfileWithObserver(manualDualObserverProfile(uri), observer)
	if err != nil {
		return nil, err
	}
	return ParseBalancedProfile(profile, id, nil)
}

func manualObserverChoices(uri string) []map[string]any {
	return BalancedObserverChoices(manualDualObserverProfile(uri))
}

func BalancedObserverChoices(profile map[string]any) []map[string]any {
	choices := make([]map[string]any, 0, 2)
	available := 0
	for _, name := range []string{"observatory", "burstObservatory"} {
		if !has(profile, name) {
			continue
		}
		choice := map[string]any{"id": name, "available": false}
		selected, err := BalancedProfileWithObserver(profile, name)
		if err != nil {
			return nil
		}
		record, err := parseBalancedProfile(selected, "manual-preview", nil)
		if err == nil {
			compiled, err := validateBalancedProfile(record)
			if err != nil {
				return nil
			}
			available++
			choice["available"] = true
			subjects, _ := compiled.observer["subjectSelector"].([]any)
			choice["subjectCount"] = len(subjects)
			if name == "observatory" {
				choice["probeURL"] = compiled.observer["probeURL"]
				choice["probeInterval"] = compiled.observer["probeInterval"]
			} else {
				choice["probeURL"] = get(compiled.observer, "pingConfig", "destination")
				choice["probeInterval"] = get(compiled.observer, "pingConfig", "interval")
			}
		}
		choices = append(choices, choice)
	}
	if available == 0 {
		return nil
	}
	return choices
}
