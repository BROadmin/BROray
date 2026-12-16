package subscriptions

import (
	"sort"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
)

const profileObserverChoiceField = "profileObserverChoice"
const profileObserverSelectionsField = "profileObserverSelections"
const profileObserverRequiredCode = "PROFILE_OBSERVER_SELECTION_REQUIRED"

type observerSelection struct{ observer, revision string }

func validObserverName(name string) bool { return name == "observatory" || name == "burstObservatory" }

func readObserverSelections(value any) (map[string]observerSelection, bool) {
	if value == nil {
		return nil, true
	}
	m, ok := value.(map[string]any)
	if !ok || len(m) > maxNodes {
		return nil, false
	}
	result := make(map[string]observerSelection, len(m))
	for key, raw := range m {
		object, _ := raw.(map[string]any)
		entry, ok := parseObserverSelection(object)
		if !ok || len(object) != 2 || !pendingProfileDigest(key) {
			return nil, false
		}
		result[key] = entry
	}
	return result, true
}

func parseObserverSelection(raw map[string]any) (observerSelection, bool) {
	name, _ := raw["observer"].(string)
	revision, _ := raw["revision"].(string)
	return observerSelection{name, revision}, validObserverName(name) && pendingProfileDigest(revision)
}

func observerProfileKey(profile map[string]any, sourceID, origin string, index int) (key string, named bool) {
	if name, _ := profile["remarks"].(string); name != "" {
		key, _ := compat.CanonicalSHA256(map[string]any{"source": sourceID, "name": name})
		return key, true
	}
	key, _ = compat.CanonicalSHA256(map[string]any{"source": sourceID, "origin": origin, "index": index})
	return key, false
}

func observerRevision(profile map[string]any, key, observer string, named bool) string {
	if _, exists := profile[observer]; !exists {
		return ""
	}
	input := map[string]any{"profileKey": key, "observer": observer, "config": profile[observer]}
	if !named {
		// An unnamed profile can move to another slot. Bind any approval to
		// the exact source so it cannot silently follow a different endpoint.
		input["profile"] = profile
	}
	revision, _ := compat.CanonicalSHA256(input)
	return revision
}

func stageObserverProfiles(entries map[int]map[string]any, selections map[string]observerSelection, sourceID, origin string) (map[int]map[string]any, []map[string]any, *subErr) {
	if len(entries) == 0 {
		return entries, nil, nil
	}
	indices := make([]int, 0, len(entries))
	for index := range entries {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	profiles := make(map[int]map[string]any, len(entries))
	seen := make(map[string]string, len(entries))
	var pending []map[string]any
	for _, index := range indices {
		profile := entries[index]
		profiles[index] = profile
		key, named := observerProfileKey(profile, sourceID, origin, index)
		selection, chosen := selections[key]
		_, standard := profile["observatory"]
		_, burst := profile["burstObservatory"]
		if !chosen && !(standard && burst) {
			continue
		}
		identity, _ := compat.CanonicalSHA256(profile)
		if old, exists := seen[key]; exists && old != identity {
			return nil, nil, fail("BALANCED_PROFILE_INVALID", "Профили Xray с одинаковым именем содержат разные настройки наблюдателей.")
		}
		if chosen && observerRevision(profile, key, selection.observer, named) == selection.revision {
			selected, err := servers.BalancedProfileWithObserver(profile, selection.observer)
			if err != nil {
				return nil, nil, fail("BALANCED_PROFILE_INVALID", parseReason(err))
			}
			seen[key], profiles[index] = identity, selected
			continue
		}
		if seen[key] == identity {
			continue
		}
		seen[key] = identity
		options := servers.BalancedObserverChoices(profile)
		if len(options) == 0 {
			return nil, nil, fail("BALANCED_PROFILE_INVALID", "В профиле Xray нет доступного наблюдателя. Прежняя конфигурация сохранена.")
		}
		for _, option := range options {
			if option["available"] == true {
				observer, _ := option["id"].(string)
				option["revision"] = observerRevision(profile, key, observer, named)
			}
		}
		pending = append(pending, map[string]any{"profileKey": key, "name": profile["remarks"], "options": options})
	}
	if len(pending) > 0 {
		return nil, pending, fail(profileObserverRequiredCode, "Выберите наблюдателя профиля Xray. Прежняя конфигурация сохранена.")
	}
	return profiles, nil, nil
}

func confirmedObserverChoice(record map[string]any, raw any) (string, observerSelection, *subErr) {
	choice, _ := raw.(map[string]any)
	key, _ := choice["profileKey"].(string)
	selection, valid := parseObserverSelection(choice)
	if !valid || len(choice) != 3 || !pendingProfileDigest(key) {
		return "", observerSelection{}, fail("PROFILE_OBSERVER_INVALID", "Выберите наблюдателя из последней проверки подписки.")
	}
	result, _ := record["lastUpdateResult"].(map[string]any)
	if record["lastUpdateStatus"] == "error" && result["errorCode"] == profileObserverRequiredCode {
		profiles, _ := result["observerChoices"].([]any)
		for _, raw := range profiles {
			profile, _ := raw.(map[string]any)
			if profile["profileKey"] != key {
				continue
			}
			options, _ := profile["options"].([]any)
			for _, raw := range options {
				option, _ := raw.(map[string]any)
				if option["available"] == true && option["id"] == selection.observer && option["revision"] == selection.revision {
					return key, selection, nil
				}
			}
		}
	}
	return "", observerSelection{}, fail("PROFILE_OBSERVER_SELECTION_STALE", "Выбор наблюдателя устарел. Повторите проверку подписки.")
}

func recordObserverChoice(record map[string]any, key string, selection observerSelection) {
	stored, _ := record[profileObserverSelectionsField].(map[string]any)
	stored = clone(stored)
	stored[key] = map[string]any{"observer": selection.observer, "revision": selection.revision}
	record[profileObserverSelectionsField] = stored

	result, _ := record["lastUpdateResult"].(map[string]any)
	result = clone(result)
	profiles, _ := result["observerChoices"].([]any)
	remaining := make([]any, 0, len(profiles))
	for _, raw := range profiles {
		profile, _ := raw.(map[string]any)
		if profile["profileKey"] != key {
			remaining = append(remaining, raw)
		}
	}
	if len(remaining) == 0 {
		delete(result, "observerChoices")
		record["lastError"] = "Выбор наблюдателя сохранён. Обновите подписку."
	} else {
		result["observerChoices"] = remaining
	}
	record["lastUpdateResult"] = result
}
