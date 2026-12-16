package subscriptions

import "github.com/BROadmin/broray/internal/compat"

const (
	profileImportModeField     = "profileImportMode"
	profileImportChoiceField   = "profileImportChoice"
	profileImportRevisionField = "profileImportRevision"
	profileImportModeReview    = "review"
	profileImportModeManaged   = "profile"
	profileImportModeServers   = "servers"
	profileImportRequiredCode  = "PROFILE_IMPORT_MODE_REQUIRED"
)

func validProfileImportMode(mode any) bool {
	value, _ := mode.(string)
	return value == profileImportModeReview || value == profileImportModeManaged || value == profileImportModeServers
}

func confirmedProfileImportMode(record map[string]any, value any) (string, *subErr) {
	choice, ok := value.(map[string]any)
	mode, _ := choice["mode"].(string)
	if !ok || len(choice) != 2 || (mode != profileImportModeManaged && mode != profileImportModeServers) {
		return "", fail("PROFILE_IMPORT_MODE_INVALID", "Выберите способ импорта профиля Xray.")
	}
	result, _ := record["lastUpdateResult"].(map[string]any)
	want, _ := result[profileImportRevisionField].(string)
	got, _ := choice["revision"].(string)
	if want == "" || got != want {
		return "", fail("PROFILE_IMPORT_MODE_STALE", "Проверьте подписку повторно и выберите способ импорта.")
	}
	return mode, nil
}

func offerProfileImportMode(result map[string]any, stage *staged) {
	if stage != nil && stage.BalancedInput {
		result[profileImportRevisionField] = compat.RandHex(16)
	}
}

func stageNodesWithProfileChoices(subID string, ex *extracted, enabled bool, progress func(int, int), selections map[string]observerSelection, origin, mode string) (*staged, *subErr) {
	if ex.BalancedInput && mode == profileImportModeReview {
		return &staged{Received: len(ex.Lines), BalancedInput: true},
			fail(profileImportRequiredCode, "Выберите способ импорта Xray. Прежняя конфигурация сохранена.")
	}
	return stageNodesWithObserverSelections(subID, ex, enabled, progress, selections, origin)
}
