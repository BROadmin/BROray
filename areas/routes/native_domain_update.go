package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
)

const (
	nativeUpdateCheck   = "routes:domain-catalog-check"
	nativeUpdateApply   = "routes:domain-catalog-apply"
	nativeUpdateRecover = "routes:domain-catalog-recover"
)

type domainUpdateSettings struct {
	IntervalHours int  `json:"intervalHours"`
	AutoApply     bool `json:"autoApply"`
}

type domainUpdateCandidate struct {
	Before       string   `json:"before"`
	Revision     string   `json:"revision"`
	Hash         string   `json:"hash"`
	Added        []string `json:"added"`
	Removed      []string `json:"removed"`
	AddedCount   int      `json:"addedCount"`
	RemovedCount int      `json:"removedCount"`
}

type domainUpdateReport struct {
	CheckedAt     time.Time                        `json:"checkedAt"`
	Result        string                           `json:"result"`
	Candidates    map[string]domainUpdateCandidate `json:"candidates"`
	Failed        int                              `json:"failed"`
	ApplyFailures map[string]string                `json:"applyFailures,omitempty"`
}

type domainUpdatePrepared struct {
	preview   nativeDomainPreview
	candidate domainUpdateCandidate
}

func readDomainUpdateJSON(path string, max int, out any) error {
	raw, err := platform.ReadRegularNoFollow(path)
	if err != nil {
		return err
	}
	if len(raw) > max || !utf8.Valid(raw) {
		return errors.New("domain update receipt too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("invalid domain update receipt")
	}
	return nil
}

func writeDomainUpdateJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return platform.WriteFileAtomicNoFollow(path, raw, 0600)
}

func (e *engine) domainUpdateSettings() (s domainUpdateSettings, err error) {
	err = readDomainUpdateJSON(e.p("domain-update-settings.json"), 1024, &s)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err == nil && !validInterval(s.IntervalHours) {
		err = errors.New("invalid domain update interval")
	}
	return
}

func (e *engine) domainUpdateReport() (r domainUpdateReport, err error) {
	err = readDomainUpdateJSON(e.p("domain-update-status.json"), 4<<20, &r)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if r.Candidates == nil {
		r.Candidates = map[string]domainUpdateCandidate{}
	}
	return
}

func domainUpdateFingerprint(value any) string {
	data, _ := json.Marshal(value)
	return sha256Hex(data)
}

func (e *engine) domainUpdateView() (any, error) {
	settings, err := e.domainUpdateSettings()
	if err != nil {
		return nil, domainUpdateStateError()
	}
	report, err := e.domainUpdateReport()
	if err != nil {
		return nil, domainUpdateStateError()
	}
	_, checking := e.queue.FindLive(nativeUpdateCheck, "catalog")
	pending, pendingErr := e.readNativeUpdateTransaction()
	recovery := ""
	if pending != nil {
		recovery = pending.Before.Preview.ID
	}
	if pendingErr != nil {
		recovery = "unknown"
	}
	var next, last any
	if !report.CheckedAt.IsZero() {
		last = report.CheckedAt
	}
	if settings.IntervalHours > 0 {
		next = nowFn().UTC()
		if last != nil {
			next = report.CheckedAt.Add(time.Duration(settings.IntervalHours) * time.Hour)
		}
	}
	rows := map[string]any{}
	for id, candidate := range report.Candidates {
		_, applying := e.queue.FindLive(nativeUpdateApply, id)
		preset, _ := nativeDomainPresetByID(id)
		rows[id] = obj{"name": preset.Name, "failure": report.ApplyFailures[id], "token": domainUpdateFingerprint(candidate), "revision": candidate.Revision, "added": candidate.Added,
			"removed": candidate.Removed, "addedCount": candidate.AddedCount, "removedCount": candidate.RemovedCount, "applying": applying}
	}
	return obj{"revision": domainUpdateFingerprint(settings), "intervalHours": settings.IntervalHours, "autoApply": settings.AutoApply,
		"checking": checking, "recovery": recovery, "result": report.Result, "failed": report.Failed, "lastCheck": last,
		"nextCheck": next, "paused": e.queue.Paused(), "candidates": rows}, nil
}

func domainUpdateStateError() error {
	return cgi.E(409, "DOMAIN_UPDATE_STATE_UNCONFIRMED", "Не удалось подтвердить настройки или результаты проверки готовых списков.")
}

func domainUpdateChanged() error {
	return cgi.E(409, "DOMAIN_UPDATE_CHANGED", "Версия списка или настройки изменились. Повторите проверку.")
}

func hNativeDomainUpdate(e *engine, c *cgi.Req) (any, error) {
	if c.R.Method == http.MethodGet {
		return e.domainUpdateView()
	}
	if err := requestGuard(c); err != nil {
		return nil, err
	}
	value, err := strictjson.Decode(c.Body())
	body, ok := value.(map[string]any)
	invalid := cgi.E(400, "DOMAIN_UPDATE_REQUEST_INVALID", "Проверьте параметры обновления готовых списков.")
	if err != nil || !ok {
		return nil, invalid
	}
	action, _ := body["action"].(string)
	switch action {
	case "settings":
		hours, valid := intOf(body["intervalHours"])
		auto, isBool := body["autoApply"].(bool)
		revision, _ := body["expectedRevision"].(string)
		if len(body) != 4 || !valid || !validInterval(hours) || !isBool || len(revision) != 64 {
			return nil, invalid
		}
		release, ok := e.lock.TryAcquire("routes", nativeUpdateCheck, "settings")
		if !ok {
			return nil, cgi.E(409, "POLICY_BUSY", "Дождитесь завершения текущей операции.")
		}
		defer release()
		settings, err := e.domainUpdateSettings()
		if err != nil {
			return nil, domainUpdateStateError()
		}
		if domainUpdateFingerprint(settings) != revision {
			return nil, domainUpdateChanged()
		}
		if err := writeDomainUpdateJSON(e.p("domain-update-settings.json"), domainUpdateSettings{hours, auto}); err != nil {
			return nil, domainUpdateStateError()
		}
	case "check":
		if len(body) != 1 {
			return nil, invalid
		}
		if _, err := e.queue.Enqueue(nativeUpdateCheck, "catalog", "USER", ""); err != nil {
			return nil, domainUpdateStateError()
		}
	case "apply":
		id, _ := body["id"].(string)
		token, _ := body["token"].(string)
		if len(body) != 3 || !e.domainUpdatePreset(id) || len(token) != 64 {
			return nil, invalid
		}
		if _, err := e.domainUpdatePending(id, token); err != nil {
			return nil, err
		}
		if _, err := e.queue.Enqueue(nativeUpdateApply, id, "USER", token); err != nil {
			return nil, domainUpdateStateError()
		}
	case "recover":
		if len(body) != 1 {
			return nil, invalid
		}
		pending, err := e.readNativeUpdateTransaction()
		if err != nil || pending == nil {
			return nil, domainUpdateStateError()
		}
		if _, err := e.queue.Enqueue(nativeUpdateRecover, pending.Before.Preview.ID, "USER", ""); err != nil {
			return nil, domainUpdateStateError()
		}
	default:
		return nil, invalid
	}
	return e.domainUpdateView()
}

func (e *engine) domainUpdatePreset(id string) bool {
	preset, ok := nativeDomainPresetByID(id)
	return ok && !preset.Retired && e.published != nil && e.publicListing().service(id).ID == id
}

func (e *engine) enqueueDueDomainUpdate() {
	if e.published == nil || e.queue.Paused() || e.nativeUpdateRecoveryPending() {
		return
	}
	settings, err := e.domainUpdateSettings()
	if err != nil || settings.IntervalHours == 0 {
		return
	}
	report, err := e.domainUpdateReport()
	if err == nil && !nowFn().Before(report.CheckedAt.Add(time.Duration(settings.IntervalHours)*time.Hour)) {
		_, _ = e.queue.Enqueue(nativeUpdateCheck, "catalog", "SCHEDULER", "")
	}
}

func (e *engine) defineDomainUpdateQueue() {
	e.queue.Define(compat.ActionSpec{Name: nativeUpdateCheck, Type: "route_policy", Priority: map[string]int{"USER": 3, "*": 7},
		Stages: []compat.Stage{{Name: "checking", Phase: "checking", Run: e.checkDomainUpdate}}})
	e.queue.Define(compat.ActionSpec{Name: nativeUpdateApply, Type: "route_policy", Priority: map[string]int{"USER": 3, "*": 7},
		Stages: []compat.Stage{{Name: "fetch", Phase: "fetching", Run: e.prepareDomainUpdate},
			{Name: "apply", Phase: "committing", Global: true, Protected: true, Run: e.applyDomainUpdate}}})
	e.queue.Define(compat.ActionSpec{Name: nativeUpdateRecover, Type: "route_policy", Priority: map[string]int{"*": 3},
		Stages: []compat.Stage{{Name: "apply", Phase: "recovering", Global: true, Protected: true, Run: e.recoverDomainUpdate}}})
}

func (e *engine) checkDomainUpdate(t *compat.Task) error {
	if e.nativeUpdateRecoveryPending() {
		return errNativeUpdateRecovery
	}
	settings, err := e.domainUpdateSettings()
	if err != nil {
		return domainUpdateStateError()
	}
	if t.Source == "SCHEDULER" && (settings.IntervalHours == 0 || e.queue.Paused()) {
		return nil
	}
	report := domainUpdateReport{Result: "unchanged", Candidates: map[string]domainUpdateCandidate{}}
	err = e.fillDomainUpdateReport(t.Ctx, &report)
	if t.Ctx.Err() != nil {
		return t.Ctx.Err()
	}
	report.CheckedAt = nowFn().UTC()
	if err != nil {
		report.Result = "failed"
	} else if report.Failed != 0 {
		report.Result = "partial"
	} else if len(report.Candidates) != 0 {
		report.Result = "ready"
	}
	if saveErr := writeDomainUpdateJSON(e.p("domain-update-status.json"), report); saveErr != nil {
		return domainUpdateStateError()
	}
	if err == nil && t.Source == "SCHEDULER" && settings.AutoApply && !e.queue.Paused() {
		for id, candidate := range report.Candidates {
			if _, queueErr := e.queue.Enqueue(nativeUpdateApply, id, "SCHEDULER", domainUpdateFingerprint(candidate)); queueErr != nil {
				return domainUpdateStateError()
			}
		}
	}
	return err
}

func (e *engine) fillDomainUpdateReport(ctx context.Context, report *domainUpdateReport) error {
	unavailable := errors.New("DOMAIN_UPDATE_SOURCE_UNAVAILABLE: Не удалось проверить каталог готовых списков.")
	if e.published == nil {
		return unavailable
	}
	ids, err := nativeDomainRecordIDs(e.root)
	if err != nil {
		return domainUpdateStateError()
	}
	installed := map[string]*nativeDomainRecord{}
	for _, id := range ids {
		preset, ok := nativeDomainPresetByID(id)
		if !ok || preset.Retired {
			continue
		}
		before, err := readNativeDomainRecord(nativeDomainRecordPath(e.root, id), id)
		if err != nil {
			report.Failed++
		} else if before != nil && before.Phase == "enabled" {
			installed[id] = before
		}
	}
	if len(installed) == 0 {
		return nil
	}
	e.published.refreshMu.Lock()
	version, _, _, err := e.refreshPublished(ctx)
	e.published.refreshMu.Unlock()
	if err != nil {
		return unavailable
	}
	for id, before := range installed {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		preview, err := e.domainUpdatePreview(ctx, id, "catalog-"+version)
		if err != nil {
			report.Failed++
			continue
		}
		if candidate, changed := previewDomainUpdate(before, preview); changed {
			report.Candidates[id] = candidate
		}
	}
	return nil
}

func (e *engine) domainUpdatePreview(ctx context.Context, id, revision string) (nativeDomainPreview, error) {
	unavailable := errors.New("DOMAIN_UPDATE_LIST_UNAVAILABLE: Не удалось подтвердить новый состав готового списка.")
	if !e.domainUpdatePreset(id) {
		return nativeDomainPreview{}, unavailable
	}
	preview, err := e.nativePublishedPreview(ctx, id, revision)
	if err != nil || len(preview.Domains) == 0 {
		return nativeDomainPreview{}, unavailable
	}
	for _, entry := range preview.Skipped {
		if entry.Reason == "invalid-native-ip" || entry.Reason == "invalid-native-name" {
			return nativeDomainPreview{}, unavailable
		}
	}
	return preview, nil
}

func previewDomainUpdate(before *nativeDomainRecord, preview nativeDomainPreview) (domainUpdateCandidate, bool) {
	c := domainUpdateCandidate{Before: domainUpdateFingerprint(before), Revision: preview.Revision, Hash: preview.Hash}
	diff := func(from, to []string) ([]string, int) {
		set := make(map[string]bool, len(from))
		for _, x := range from {
			set[x] = true
		}
		first := []string{}
		count := 0
		for _, x := range to {
			if !set[x] {
				count++
				if len(first) < 64 {
					first = append(first, x)
				}
			}
		}
		sort.Strings(first)
		return first, count
	}
	c.Added, c.AddedCount = diff(before.Preview.Domains, preview.Domains)
	c.Removed, c.RemovedCount = diff(preview.Domains, before.Preview.Domains)
	return c, c.AddedCount+c.RemovedCount > 0
}

func (e *engine) domainUpdatePending(id, token string) (domainUpdateCandidate, error) {
	report, err := e.domainUpdateReport()
	if err != nil {
		return domainUpdateCandidate{}, domainUpdateStateError()
	}
	candidate, ok := report.Candidates[id]
	if !ok || token != domainUpdateFingerprint(candidate) {
		return domainUpdateCandidate{}, domainUpdateChanged()
	}
	return candidate, nil
}

func (e *engine) prepareDomainUpdate(t *compat.Task) error {
	if e.nativeUpdateRecoveryPending() {
		return errNativeUpdateRecovery
	}
	candidate, err := e.domainUpdatePending(t.Target, t.Context)
	if err != nil {
		return err
	}
	before, err := readNativeDomainRecord(nativeDomainRecordPath(e.root, t.Target), t.Target)
	if err != nil || before == nil || before.Phase != "enabled" || candidate.Before != domainUpdateFingerprint(before) {
		return domainUpdateChanged()
	}
	preview, err := e.domainUpdatePreview(t.Ctx, t.Target, candidate.Revision)
	if err != nil {
		return err
	}
	actual, changed := previewDomainUpdate(before, preview)
	if !changed || preview.Hash != candidate.Hash || domainUpdateFingerprint(actual) != t.Context {
		return domainUpdateChanged()
	}
	t.Set("prepared", domainUpdatePrepared{preview, candidate})
	return nil
}

func (e *engine) applyDomainUpdate(t *compat.Task) error {
	settings, err := e.domainUpdateSettings()
	if err != nil {
		return domainUpdateStateError()
	}
	if t.Source == "SCHEDULER" && (!settings.AutoApply || settings.IntervalHours == 0 || e.queue.Paused()) {
		return nil
	}
	prepared, ok := t.Get("prepared").(domainUpdatePrepared)
	if !ok || !e.domainUpdatePreset(t.Target) {
		return domainUpdateChanged()
	}
	manifest := e.publicListing()
	row := manifest.service(t.Target)
	_, currentHash := nativePublishedIPAndHash(row)
	if row.ID != t.Target || prepared.preview.Revision != "catalog-"+manifest.Version || prepared.preview.Hash != currentHash {
		return domainUpdateChanged()
	}
	if _, err := e.domainUpdatePending(t.Target, t.Context); err != nil {
		return err
	}
	path := nativeDomainRecordPath(e.root, t.Target)
	before, err := readNativeDomainRecord(path, t.Target)
	if err != nil || before == nil || domainUpdateFingerprint(before) != prepared.candidate.Before {
		return domainUpdateChanged()
	}
	report, err := e.domainUpdateReport()
	if err != nil {
		return domainUpdateStateError()
	}
	if err := e.replaceNativeDomainList(compat.WithFence(t.Ctx), before, prepared.preview); err != nil {
		if report.ApplyFailures == nil {
			report.ApplyFailures = map[string]string{}
		}
		report.ApplyFailures[t.Target] = "Не удалось применить обновление."
		if errors.Is(err, errNativeUpdateRolledBack) {
			report.ApplyFailures[t.Target] = "Обновление не применено. Рабочий список восстановлен."
		}
		_ = writeDomainUpdateJSON(e.p("domain-update-status.json"), report)
		return err
	}
	delete(report.Candidates, t.Target)
	delete(report.ApplyFailures, t.Target)
	if len(report.Candidates) == 0 && report.Failed == 0 {
		report.Result = "applied"
	}
	return writeDomainUpdateJSON(e.p("domain-update-status.json"), report)
}

func sameNativeDomainPreview(a, b nativeDomainPreview) bool {
	return a.ID == b.ID && a.Revision == b.Revision && a.Hash == b.Hash && slices.Equal(a.Domains, b.Domains)
}
