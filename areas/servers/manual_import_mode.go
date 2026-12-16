package servers

import (
	"context"
	"encoding/hex"
	"os"
	"strings"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/xrayimport"
)

const (
	manualProfileMode = "profile"
	manualServersMode = "servers"
	manualImportLimit = 50
)

const importModeWarning = "Балансировка и правила группы не будут применяться."

type manualImportChoice struct {
	mode      string
	item      int
	canonical string
}

func readManualImportChoice(body map[string]any) (manualImportChoice, error) {
	var choice manualImportChoice
	mode, _ := body["importMode"].(string)
	if !has(body, "importMode") && !has(body, "importItem") && !has(body, "importCanonical") {
		return choice, nil
	}
	if !in(mode, manualProfileMode, manualServersMode) {
		return choice, cgi.E(400, "IMPORT_MODE_INVALID", "Выберите способ импорта профиля Xray.")
	}
	choice.mode = mode
	if has(body, "importItem") {
		item, ok := num(body["importItem"])
		if !ok || item < 1 || item > manualImportLimit || item != float64(int(item)) {
			return choice, cgi.E(400, "IMPORT_ITEM_INVALID", "Выберите сервер из результатов предпросмотра.")
		}
		choice.item = int(item)
	}
	choice.canonical, _ = body["importCanonical"].(string)
	if body["preview"] != true {
		key, err := hex.DecodeString(choice.canonical)
		if choice.item == 0 || err != nil || len(key) != 32 || choice.canonical != strings.ToLower(choice.canonical) {
			return choice, cgi.E(400, "IMPORT_ITEM_INVALID", "Подтвердите сервер после предпросмотра.")
		}
	}
	return choice, nil
}

func manualJSONInputs(uri string, separate bool) (xrayimport.Result, error) {
	raw := []byte(uri)
	if !xrayimport.LooksJSON(raw) {
		if strings.Contains(uri, "://") {
			return xrayimport.Result{}, xrayimport.ErrDocument
		}
		var ok bool
		raw, ok = xrayimport.DecodeBase64(raw)
		if !ok || !xrayimport.LooksJSON(raw) {
			return xrayimport.Result{}, xrayimport.ErrDocument
		}
	}
	if separate {
		return xrayimport.DecodeJSONEndpoints(raw, manualImportLimit, serverImportChecks())
	}
	return xrayimport.DecodeJSON(raw, manualImportLimit, serverImportChecks())
}

func parseManualJSONItem(input xrayimport.Input, id, observer string) (Record, *ParseError) {
	if observer != "" {
		profile := input.BalancedProfile
		if !has(profile, "observatory") || !has(profile, "burstObservatory") {
			return nil, nativeError("observatory.selection")
		}
		selected, err := BalancedProfileWithObserver(profile, observer)
		if err != nil {
			return nil, err
		}
		input.BalancedProfile = selected
	}
	return parseXrayImportInput(input, id, nil)
}

func (s *svc) previewImportChoice(uri, observer string, choice manualImportChoice) (map[string]any, error) {
	parsed, err := manualJSONInputs(uri, choice.mode == manualServersMode)
	if choice.mode == "" {
		view, oldErr := s.preview(uri, observer)
		if err != nil || !parsed.HasBalancedProfiles || observer != "" {
			return view, oldErr
		}
		if view == nil {
			view = map[string]any{}
		}
		view["importModeChoices"] = []map[string]string{
			{"id": manualProfileMode, "label": "Импортировать профиль с балансировкой"},
			{"id": manualServersMode, "label": "Импортировать отдельные серверы", "warning": importModeWarning},
		}
		return view, nil
	}
	if err != nil || !parsed.HasBalancedProfiles || len(parsed.Inputs) == 0 || len(parsed.Inputs) > manualImportLimit {
		return nil, cgi.E(400, "IMPORT_MODE_INVALID", "Для выбранного способа нужен JSON с группами Xray и не более 50 записей.")
	}
	if choice.item > len(parsed.Inputs) || observer != "" && choice.item == 0 {
		return nil, cgi.E(400, "IMPORT_ITEM_INVALID", "Выберите сервер из результатов предпросмотра.")
	}
	balancedSupport := s.supportViewChecker(s.d.Ctx)
	preview := func(input xrayimport.Input, index int) map[string]any {
		item := map[string]any{"importItem": index}
		if observer == "" {
			if options := BalancedObserverChoices(input.BalancedProfile); len(options) == 2 {
				item["observerChoices"] = options
				return item
			}
		}
		rec, parseErr := parseManualJSONItem(input, "manual-preview", observer)
		if parseErr != nil {
			item["error"] = parseErr.Text()
			return item
		}
		support := connectionSupport
		if rec["protocol"] == BalancedProfileProtocol {
			support = balancedSupport
		}
		view, err := s.importPreview(rec, support)
		if err != nil {
			item["error"] = "Конфигурация не прошла проверку."
			return item
		}
		view["importItem"] = index
		return view
	}
	if choice.item > 0 {
		return preview(parsed.Inputs[choice.item-1], choice.item), nil
	}
	items := make([]map[string]any, 0, len(parsed.Inputs))
	for index, input := range parsed.Inputs {
		items = append(items, preview(input, index+1))
	}
	out := map[string]any{"items": items}
	if choice.mode == manualServersMode {
		out["importModeWarning"] = importModeWarning
	}
	return out, nil
}

func (s *svc) commitImportChoice(uri, observer string, choice manualImportChoice) (any, error) {
	if choice.mode == "" {
		return s.importCommit(uri, observer)
	}
	return s.job("import", "USER", func(ctx context.Context, op *compat.Operation) (any, error) {
		op.Phase("parsing")
		parsed, err := manualJSONInputs(uri, choice.mode == manualServersMode)
		if err != nil || !parsed.HasBalancedProfiles || len(parsed.Inputs) > manualImportLimit || choice.item > len(parsed.Inputs) {
			return nil, cgi.E(400, "IMPORT_ITEM_INVALID", "Выберите сервер из результатов предпросмотра.")
		}
		id, err := NewManualID(s.d)
		if err != nil {
			return nil, opFailed(err.(*ParseError).Text())
		}
		rec, parseErr := parseManualJSONItem(parsed.Inputs[choice.item-1], id, observer)
		if parseErr != nil {
			return nil, opFailed(parseErr.Text())
		}
		key, err := CanonicalKey(rec)
		if err != nil || key != choice.canonical {
			return nil, cgi.E(409, "IMPORT_PREVIEW_CHANGED", "Конфигурация изменилась. Выполните предпросмотр повторно.")
		}
		old, err := s.duplicateImportRecord(key)
		if err != nil {
			return nil, err
		}
		if old != nil {
			return map[string]any{"imported": true, "id": old["id"]}, nil
		}
		if _, err := os.Lstat(RecordPath(s.d, id)); !os.IsNotExist(err) {
			return nil, opFailed("")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return s.writeManualImport(rec, id, op)
	})
}
