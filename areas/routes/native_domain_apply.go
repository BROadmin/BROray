package routes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/routepolicy"
)

type nativeDomainRecord struct {
	Group       string                       `json:"group"`
	Description string                       `json:"description"`
	Interface   string                       `json:"interface"`
	Phase       string                       `json:"phase"`
	Preview     nativeDomainPreview          `json:"preview"`
	Binding     *keenetic.DomainRouteBinding `json:"binding,omitempty"`
	StartupHash string                       `json:"startupSHA256,omitempty"`
}

func nativeDomainRecordPath(root, id string) string {
	return filepath.Join(root, "native-domain-"+id+".json")
}

func nativeDomainRecordIDs(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		name, ok := strings.CutPrefix(entry.Name(), "native-domain-")
		if !ok {
			continue
		}
		id, ok := strings.CutSuffix(name, ".json")
		if ok && nativeOwnID.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func nativeOwnDescription(name string) string {
	description := []rune("BROray - " + strings.ReplaceAll(name, "\"", "'"))
	if len(description) > 128 {
		description = description[:128]
	}
	return string(description)
}

func readNativeDomainRecord(path, id string) (*nativeDomainRecord, error) {
	raw, err := platform.ReadRegularNoFollow(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record nativeDomainRecord
	if len(raw) > 4<<20 || json.Unmarshal(raw, &record) != nil || record.Preview.ID != id ||
		len(record.Preview.Domains) == 0 || record.Group == "" || !keenetic.ValidProxyName(record.Interface) ||
		(record.Phase != "creating" && record.Phase != "enabled" && record.Phase != "removing") ||
		(record.Phase != "creating" && record.Binding == nil) {
		return nil, errors.New("invalid native domain operation record")
	}
	if record.Preview.Skipped == nil {
		record.Preview.Skipped = []skippedDomainMatcher{}
	}
	return &record, nil
}

func saveNativeDomainRecord(path string, v *nativeDomainRecord) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return cgi.E(400, "NATIVE_DOMAIN_TOO_LARGE", "Список слишком велик для сохранения и безопасного отката.")
	}
	return platform.WriteFileAtomicNoFollow(path, data, 0600)
}

func (e *engine) guardNativeDomainWrite(ctx context.Context, path string, record *nativeDomainRecord) context.Context {
	return keenetic.WithDomainConfigGuard(ctx, e.T, record.StartupHash, func(hash string) error {
		record.StartupHash = hash
		return saveNativeDomainRecord(path, record)
	})
}

func nativeDomainWriteError(err error, change, preset, group string) error {
	if errors.Is(err, keenetic.ErrDomainCancelConfigUnconfirmed) {
		return cgi.E(409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED", "BROray не смог подтвердить состояние рабочей и сохранённой конфигураций Keenetic. Проверьте незавершённые изменения и повторите операцию.")
	}
	return nativeDomainMismatchError(err, change, preset, group)
}

func checkNativeDomainIPs(snapshot keenetic.DomainRouteSnapshot, iface string, preview nativeDomainPreview, publicOnly, premium bool) error {
	for _, value := range preview.Domains {
		addr, err := netip.ParseAddr(value)
		if err != nil {
			continue
		}
		public, valid := premiumIP(value)
		if (!publicOnly || valid && premiumIPNetwork(public) == "") && !premiumIPConflict(snapshot, iface, addr.Unmap()) {
			continue
		}
		if premium {
			return cgi.E(409, "PREMIUM_IP_ROUTE_CONFLICT", "Проверьте адреса и существующие маршруты Premium IP.")
		}
		return cgi.E(409, "NATIVE_DOMAIN_IP_ROUTE_CONFLICT", "IP-адрес списка конфликтует с существующим маршрутом или недопустим для этого набора.")
	}
	return nil
}

func (e *engine) nativeDomainRCI() *keenetic.RCI {
	switch t := e.T.(type) {
	case *keenetic.RCI:
		return t
	case *keenetic.Auto:
		r, _ := t.Primary.(*keenetic.RCI)
		return r
	}
	return nil
}

func hNativeDomainApply(e *engine, c *cgi.Req) (result any, resultErr error) {
	if c.R.Method == http.MethodGet {
		states := make(map[string]any)
		busy := e.d.Lock.Busy()
		var snap keenetic.DomainRouteSnapshot
		var attempted, observed bool
		ids, err := nativeDomainRecordIDs(e.root)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			record, err := readNativeDomainRecord(nativeDomainRecordPath(e.root, id), id)
			if err != nil {
				return nil, err
			}
			if record != nil {
				phase := record.Phase
				if phase == "enabled" {
					if !attempted {
						attempted = true
						rc := e.nativeDomainRCI()
						if rc != nil {
							snap, err = rc.ReadDomainRoutes(c.R.Context())
							observed = err == nil
						}
					}
					if !observed {
						phase = "unknown"
					} else if !snap.ConfirmsDomainRoute(record.Description, record.Preview.Domains, *record.Binding) {
						phase = "unconfirmed"
					}
				}
				states[id] = map[string]any{"phase": phase, "preview": record.Preview}
			}
		}
		for _, list := range premiumLists {
			if states[list.id] != nil {
				continue
			}
			saved, err := e.readSavedPremium(list)
			if err != nil {
				return nil, err
			}
			if saved != nil {
				states[list.id] = map[string]any{"phase": "disabled", "preview": saved}
			}
		}
		drafts, err := e.dnsDrafts(c.R.Context())
		if err != nil {
			return nil, err
		}
		return map[string]any{"states": states, "drafts": drafts, "busy": busy || e.d.Lock.Busy()}, nil
	}
	if err := requestGuard(c); err != nil {
		return nil, err
	}
	value, err := strictjson.Decode(c.Body())
	fields, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil, cgi.E(400, "NATIVE_DOMAIN_REQUEST_INVALID", "Проверьте параметры доменного списка.")
	}
	id, _ := fields["id"].(string)
	action, _ := fields["action"].(string)
	preset, isPreset := nativeDomainPresetByID(id)
	premium, isPremium := premiumListByID(id)
	if !nativeOwnID.MatchString(id) || (action != "enable" && action != "disable" && action != "recover" && action != "cancel") ||
		(action == "enable" && len(fields) != 4) || (action != "enable" && len(fields) != 2) {
		return nil, cgi.E(400, "NATIVE_DOMAIN_REQUEST_INVALID", "Проверьте параметры доменного списка.")
	}
	if action == "enable" && preset.Retired {
		return nil, cgi.E(400, "DOMAIN_PRESET_RETIRED", "Набор убран из каталога. Ранее включённый список можно отключить.")
	}
	rc := e.nativeDomainRCI()
	if rc == nil {
		return nil, cgi.E(501, "NATIVE_DOMAIN_RCI_REQUIRED", "Для штатных списков требуется подключение RCI к Keenetic.")
	}
	ctx, cancel := e.jobCtx()
	defer cancel()
	revision, _ := fields["sourceRevision"].(string)
	hash, _ := fields["sourceSHA256"].(string)
	var preview nativeDomainPreview
	if action == "enable" && isPreset {
		preview, err = e.nativePresetPreview(ctx, id, revision)
		if err != nil {
			return nil, err
		}
		if len(preview.Domains) == 0 || preview.Revision != revision || preview.Hash != hash {
			return nil, cgi.E(409, "NATIVE_DOMAIN_PREVIEW_CHANGED", "Состав списка изменился. Повторите предпросмотр.")
		}
	}
	release, ok := e.d.Lock.TryAcquire("routes", "routes:native-domain", id)
	if !ok {
		return nil, cgi.E(409, "POLICY_BUSY", "Дождитесь завершения текущей операции.")
	}
	defer release()
	ctx = compat.WithFence(ctx)
	if e.nativeUpdateRecoveryPending() {
		return nil, cgi.E(409, "DOMAIN_UPDATE_RECOVERY_REQUIRED", "Сначала восстановите прерванное обновление готового списка.")
	}
	if isPremium {
		if _, err := os.Lstat(e.p(premium.pending)); !errors.Is(err, os.ErrNotExist) {
			return nil, cgi.E(409, "PREMIUM_RECOVERY_REQUIRED", "Сначала восстановите список через раздел Premium.")
		}
	}
	op := e.d.Queue.StartOperation("", "route_policy", "routes:native-domain", "USER", "protected", "")
	step, routerOutcome := "read_record", "not_attempted"
	defer func() {
		if resultErr != nil {
			op.NativeRouteStep(action, step, routerOutcome)
		}
		op.Finish(resultErr)
	}()
	path := nativeDomainRecordPath(e.root, id)
	record, err := readNativeDomainRecord(path, id)
	if err != nil {
		return nil, err
	}
	premiumIPs := isPremium && premium.isIP
	publicOnly := premiumIPs || isPreset && e.published != nil
	if action == "enable" {
		if record != nil {
			return nil, cgi.E(409, "NATIVE_DOMAIN_ALREADY_TRACKED", "Список уже включён или требует восстановления.")
		}
		description := "BROray - " + preset.Name
		if !isPreset {
			pending, err := routepolicy.RecoveryPending(ctx, e.d.Root)
			if err != nil || pending {
				return nil, e.policyUncertain(errors.Join(errors.New("previous policy transaction requires recovery"), err))
			}
			var legacyEnabled bool
			preview, legacyEnabled, err = e.nativeOwnPreview(ctx, id)
			if err != nil {
				return nil, err
			}
			if legacyEnabled {
				return nil, cgi.E(409, "NATIVE_DOMAIN_LEGACY_ACTIVE", "Сначала отключите прежний маршрут этого списка в BROray.")
			}
			if len(preview.Domains) == 0 || revision != preview.Revision || hash != preview.Hash {
				return nil, cgi.E(409, "NATIVE_DOMAIN_PREVIEW_CHANGED", "Состав списка изменился. Повторите предпросмотр.")
			}
			description = nativeOwnDescription(preview.Name)
		}
		iface := e.managedInterface()
		step = "check_interface"
		target, err := e.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, e.interfaceDisplay())
		if err != nil || target.Name != iface || !keenetic.ValidProxyName(iface) {
			return nil, cgi.E(409, compat.NativeDomainInterfaceUnconfirmedCode, "Не удалось подтвердить принадлежность интерфейса BROray.")
		}
		var key [10]byte
		if _, err := rand.Read(key[:]); err != nil {
			return nil, err
		}
		group := "broray-" + hex.EncodeToString(key[:])
		step = "read_router"
		before, err := rc.ReadDomainRoutes(ctx)
		if err != nil {
			return nil, err
		}
		if err := checkNativeDomainIPs(before, iface, preview, publicOnly, premiumIPs); err != nil {
			return nil, err
		}
		if _, exists := before.Lists[group]; exists {
			return nil, errors.New("generated domain group already exists")
		}
		for _, b := range before.Bindings {
			if b.Group == group {
				return nil, errors.New("generated domain group already has a binding")
			}
		}
		record = &nativeDomainRecord{Group: group, Description: description, Interface: iface, Phase: "creating", Preview: preview}
		step = "save_intent"
		ctx = e.guardNativeDomainWrite(ctx, path, record)
		if _, err := keenetic.CheckDomainConfig(ctx, group, iface); err != nil {
			return nil, nativeDomainWriteError(err, "enable", preset.ID, group)
		}
		if err := saveNativeDomainRecord(path, record); err != nil {
			return nil, err
		}
		step, routerOutcome = "apply_list", "unconfirmed"
		op.Phase("committing")
		binding, err := rc.ChangeDomainRoute(ctx, group, record.Description, iface, preview.Domains, nil)
		if err == nil {
			step, routerOutcome = "confirm_interface", "running_present"
			err = e.confirmNativeDomainInterface(ctx, target)
		}
		if err != nil {
			recovery, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
			defer stop()
			routerOutcome = "unconfirmed"
			if rollback := rc.RemoveJournaledDomainRoute(recovery, group, record.Description, iface, preview.Domains, nil); rollback != nil {
				return nil, nativeDomainWriteError(errors.Join(err, rollback), "enable", preset.ID, group)
			}
			if check := rc.ConfirmCanceledDomainRemoval(recovery, e.T, group); check != nil {
				return nil, errors.Join(err, check)
			}
			routerOutcome = "running_absent"
			return nil, errors.Join(err, platform.RemoveRegularNoFollow(path))
		}
		record.Binding, record.Phase = &binding, "enabled"
		step = "save_record"
		if err := saveNativeDomainRecord(path, record); err != nil {
			return nil, err
		}
		return map[string]any{"phase": "enabled", "preview": preview}, nil
	}
	if record == nil {
		return map[string]any{"phase": "disabled"}, nil
	}
	if action == "disable" && record.Phase != "enabled" || action == "recover" && record.Phase == "enabled" ||
		action == "cancel" && record.Phase != "creating" {
		return nil, cgi.E(409, "NATIVE_DOMAIN_PHASE", "Обновите состояние списка перед изменением.")
	}
	ctx = e.guardNativeDomainWrite(ctx, path, record)
	if action == "recover" && record.Phase == "creating" {
		step = "check_interface"
		target, err := e.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, e.interfaceDisplay())
		if err != nil || target.Name != record.Interface || record.Interface != e.managedInterface() {
			return nil, cgi.E(409, compat.NativeDomainInterfaceUnconfirmedCode, "Не удалось подтвердить прежний интерфейс BROray. Отмените установку в карточке, затем включите список заново.")
		}
		op.Phase("recovering")
		step, routerOutcome = "apply_list", "unconfirmed"
		snapshot, err := rc.ReadDomainRoutes(ctx)
		if err != nil {
			return nil, err
		}
		if err := checkNativeDomainIPs(snapshot, record.Interface, record.Preview, publicOnly, premiumIPs); err != nil {
			return nil, err
		}
		binding, err := rc.CompleteJournaledDomainRoute(ctx, record.Group, record.Description, record.Interface, record.Preview.Domains)
		if err != nil {
			return nil, nativeDomainWriteError(err, "resume_apply", preset.ID, record.Group)
		}
		step, routerOutcome = "confirm_interface", "running_present"
		if err := e.confirmNativeDomainInterface(ctx, target); err != nil {
			return nil, err
		}
		record.Binding, record.Phase = &binding, "enabled"
		step = "save_record"
		if err := saveNativeDomainRecord(path, record); err != nil {
			return nil, err
		}
		return map[string]any{"phase": "enabled", "preview": record.Preview}, nil
	}
	if isPremium && !validSavedPremium(record.Preview, premium) {
		return nil, cgi.E(409, "PREMIUM_RECOVERY_REQUIRED", "Не удалось подтвердить состав списка Premium.")
	}
	if action == "cancel" {
		op.Phase("recovering")
		step, routerOutcome = "remove_list", "unconfirmed"
		if err := rc.CancelJournaledDomainRoute(ctx, e.T, record.Group, record.Description, record.Interface, record.Preview.Domains, record.Binding); err != nil {
			return nil, nativeDomainWriteError(err, "cancel", preset.ID, record.Group)
		}
	} else {
		if action == "disable" {
			if _, err := keenetic.CheckDomainConfig(ctx, record.Group, record.Interface); err != nil {
				return nil, nativeDomainWriteError(err, "disable", preset.ID, record.Group)
			}
			record.Phase = "removing"
			step = "save_intent"
			if err := saveNativeDomainRecord(path, record); err != nil {
				return nil, err
			}
		}
		op.Phase("recovering")
		step, routerOutcome = "remove_list", "unconfirmed"
		if err := rc.RemoveJournaledDomainRoute(ctx, record.Group, record.Description, record.Interface, record.Preview.Domains, record.Binding); err != nil {
			change := "resume_remove"
			if action == "disable" {
				change = "disable"
			}
			return nil, nativeDomainWriteError(err, change, preset.ID, record.Group)
		}
	}
	op.Phase("checking")
	step, routerOutcome = "confirm_saved_removal", "running_absent"
	if err := rc.ConfirmCanceledDomainRemoval(ctx, e.T, record.Group); err != nil {
		return nil, cgi.E(409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED", "Не удалось подтвердить удаление списка из конфигурации Keenetic. Повторите операцию.")
	}
	if isPremium {
		if err := e.savePremium(record.Preview, premium); err != nil {
			return nil, err
		}
	}
	step = "clear_record"
	if err := platform.RemoveRegularNoFollow(path); err != nil {
		return nil, err
	}
	return map[string]any{"phase": "disabled"}, nil
}

func (e *engine) confirmNativeDomainInterface(ctx context.Context, before compat.OwnedInterfaceTarget) error {
	after, err := e.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, e.interfaceDisplay())
	// Repeat only an unreadable snapshot. A confirmed mismatch stops the
	// operation, and no native write is repeated while verifying ownership.
	if errors.Is(err, compat.ErrOwnedInterfaceConfigRead) && ctx.Err() == nil {
		after, err = e.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, e.interfaceDisplay())
	}
	if err != nil {
		return cgi.E(409, compat.NativeDomainInterfaceUnconfirmedCode, "Не удалось повторно подтвердить интерфейс BROray в конфигурации Keenetic.")
	}
	if after != before || e.managedInterface() != before.Name {
		return cgi.E(409, compat.NativeDomainInterfaceChangedCode, "При применении списка изменился интерфейс BROray.")
	}
	return nil
}

func nativeDomainMismatchError(err error, change, preset, group string) error {
	var mismatch *keenetic.DomainRouteMismatch
	if !errors.As(err, &mismatch) {
		return err
	}
	return cgi.Ed(409, compat.NativeDomainMismatchCode,
		"Список или его маршрут в Keenetic отличается от сохранённого состояния BROray.",
		compat.NativeDomainDiagnostic{Change: change, Preset: preset, Group: group, Comparison: *mismatch})
}
