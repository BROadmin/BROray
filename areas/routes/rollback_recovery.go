package routes

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/platform"
)

const rollbackRestored = "Маршруты восстановлены. Можно продолжить работу."
const rollbackEvidenceMissing = "Данных для безопасного восстановления недостаточно. Скачайте диагностику на странице BROray и передайте её в поддержку."
const rollbackConfigConflict = "Конфигурация Keenetic изменилась вне этой операции. Защита сохранена. Проверьте конфигурацию и повторите восстановление."

// Only the digests of the two equal before-images are persisted. In particular,
// the transaction journal never stores the other commands or secrets of Keenetic.
// A batch is recorded before its submission because an acknowledgement can be lost.
type rollbackJournal struct {
	SchemaVersion    int
	BundleID         string
	Operation        string
	Interface        string
	RoutesSHA        string
	ConfigSHA        string
	StartupSHA       string `json:",omitempty"`
	StartupConfigSHA string `json:",omitempty"`
	Added            []planRoute
	Deleted          []planRoute
}

func newRollbackJournal(id, operation, iface string, b *baseline) *rollbackJournal {
	j := &rollbackJournal{SchemaVersion: 1, BundleID: id, Operation: operation, Interface: iface,
		RoutesSHA: sha256Hex([]byte(b.routes)), ConfigSHA: sha256Hex([]byte(b.nonRoute))}
	if b.startupRoutes != "" {
		j.StartupSHA = sha256Hex([]byte(b.startupRoutes))
		j.StartupConfigSHA = sha256Hex([]byte(b.startupNonRoute))
	}
	return j
}

func (j *rollbackJournal) write(dir string) error {
	return writeObj(filepath.Join(dir, "recovery.json"), j)
}

func (j *rollbackJournal) intent(dir string, batch []planRoute, adding bool) error {
	previous := *j
	if adding {
		j.Added = append(j.Added, batch...)
	} else {
		j.Deleted = append(j.Deleted, batch...)
	}
	if err := j.write(dir); err != nil {
		*j = previous
		return err
	}
	return nil
}

func validRollbackRoute(r planRoute, iface string) bool {
	if !reProxy.MatchString(iface) || r.Iface != iface || !validRouteNetwork(routeFamily(r.Network), r.Network, r.Prefix) ||
		r.Key != routeKey(r.Network, r.Prefix, iface) {
		return false
	}
	mask, metric := routeAttributes(r.Network, r.Prefix)
	return r.Mask == mask && r.Metric == metric && allowRouteCommand(addCmd(r)) && allowRouteCommand(removeCmd(r))
}

type rollbackTarget struct {
	route     planRoute
	before    bool
	canonical rcRoute
}

func (j *rollbackJournal) targets() (map[string]rollbackTarget, bool) {
	targets := make(map[string]rollbackTarget, len(j.Added)+len(j.Deleted))
	for _, list := range []struct {
		routes []planRoute
		before bool
	}{{j.Added, false}, {j.Deleted, true}} {
		for _, r := range list.routes {
			if !validRollbackRoute(r, j.Interface) {
				return nil, false
			}
			parsed := parseRunningConfig([]string{addCmd(r)})
			if !parsed.complete() || len(parsed.Routes) != 1 {
				return nil, false
			}
			if _, exists := targets[r.dest()]; exists {
				return nil, false
			}
			targets[r.dest()] = rollbackTarget{r, list.before, parsed.Routes[0]}
		}
	}
	return targets, true
}

// project checks that only submitted route identities can differ from the
// original snapshot. It also checks the exact attributes of each touched route.
func (j *rollbackJournal) project(snap *rcSnapshot, targets map[string]rollbackTarget) ([]string, bool) {
	if !snap.complete() || sha256Hex([]byte(snap.nonRouteCanonical())) != j.ConfigSHA {
		return nil, false
	}
	projected := &rcSnapshot{Routes: make([]rcRoute, 0, len(snap.Routes))}
	seen := make(map[string]bool, len(targets))
	for _, r := range snap.Routes {
		t, targeted := targets[r.Destination]
		if !targeted || r.Interface != j.Interface {
			projected.Routes = append(projected.Routes, r)
			continue
		}
		if seen[r.Destination] || r.Gateway != t.canonical.Gateway || r.MetricExplicit != t.canonical.MetricExplicit ||
			r.metricOr(-1) != t.canonical.metricOr(-1) || r.Automatic != t.canonical.Automatic || r.Exclusive != t.canonical.Exclusive {
			return nil, false
		}
		seen[r.Destination] = true
	}
	var cmds []string
	for _, r := range j.Deleted {
		projected.Routes = append(projected.Routes, targets[r.dest()].canonical)
		if !seen[r.dest()] {
			cmds = append(cmds, addCmd(r))
		}
	}
	// Undo additions first to avoid exhausting the route table while restoring removals.
	var remove []string
	for _, r := range j.Added {
		if seen[r.dest()] {
			remove = append(remove, removeCmd(r))
		}
	}
	return append(remove, cmds...), sha256Hex([]byte(projected.routeStateKey())) == j.RoutesSHA
}

// An ordinary repair can re-add exact owned routes missing only from the
// working configuration. The saved configuration must already equal the
// planned result, so the repair will never save a router-wide draft.
func (e *engine) captureBATRepairBaseline(ctx context.Context, plan *syncPlan, adds []planRoute) (*baseline, bool) {
	if len(adds) == 0 {
		return nil, false
	}
	owned := 0
	for _, d := range plan.Desired {
		if d.Status == "create" && d.Registered && slices.Contains(d.Owners, plan.BundleID) {
			owned++
		}
	}
	if owned != len(adds) {
		return nil, false
	}
	run, saved, err := e.recoverySnapshots(ctx)
	if err != nil || run.routeStateKey() != plan.Snap.routeStateKey() {
		return nil, false
	}
	b := &baseline{routes: run.routeStateKey(), nonRoute: run.nonRouteCanonical(),
		startupRoutes: saved.routeStateKey(), startupNonRoute: saved.nonRouteCanonical()}
	j := newRollbackJournal(plan.BundleID, "sync", plan.Iface, b)
	j.Added = adds
	targets, ok := j.targets()
	diff, valid := j.project(saved, targets)
	if !ok || !valid || len(diff) != len(adds) {
		return nil, false
	}
	return b, true
}

func (e *engine) localDeleteBaseline(ctx context.Context, planSnap *rcSnapshot) (*baseline, bool) {
	run, saved, err := e.recoverySnapshots(ctx)
	if err != nil || run.routeStateKey() != planSnap.routeStateKey() {
		return nil, false
	}
	return &baseline{routes: run.routeStateKey(), nonRoute: run.nonRouteCanonical(),
		startupRoutes: saved.routeStateKey(), startupNonRoute: saved.nonRouteCanonical()}, true
}

func (e *engine) recoverySnapshots(ctx context.Context) (*rcSnapshot, *rcSnapshot, error) {
	run, err := e.fetchConfig(ctx)
	if err != nil || !run.complete() {
		return nil, nil, errors.New("Не удалось прочитать рабочую конфигурацию Keenetic. Повторите восстановление.")
	}
	startup, err := e.fetchStartup(ctx)
	if err != nil || !startup.complete() {
		return nil, nil, errors.New("Не удалось прочитать сохранённую конфигурацию Keenetic. Повторите восстановление.")
	}
	return run, startup, nil
}

// Save only after proving that publishing Keenetic's running configuration
// will not also publish unrelated drafts.
func (e *engine) saveRouteTransaction(ctx context.Context, j *rollbackJournal) error {
	targets, ok := j.targets()
	if !ok || j.Interface != e.managedInterface() {
		return errors.New(rollbackEvidenceMissing)
	}
	run, saved, err := e.recoverySnapshots(ctx)
	if err != nil {
		return err
	}
	if _, ok := j.project(run, targets); !ok {
		return errors.New(rollbackConfigConflict)
	}
	if j.StartupSHA != "" {
		if !j.matchesStartup(run) || !j.matchesStartup(saved) {
			return errors.New(rollbackConfigConflict)
		}
		return nil
	}
	if _, ok := j.project(saved, targets); !ok {
		return errors.New(rollbackConfigConflict)
	}
	return e.save(ctx)
}

func (e *engine) restoreNativeRollback(ctx context.Context, j *rollbackJournal) error {
	targets, ok := j.targets()
	if !ok || j.Interface != e.managedInterface() {
		return errors.New(rollbackEvidenceMissing)
	}
	for {
		running, startup, err := e.recoverySnapshots(ctx)
		if err != nil {
			return err
		}
		cmds, runningOK := j.project(running, targets)
		var savedDiff []string
		startupOK := j.matchesStartup(startup)
		if j.StartupSHA == "" {
			savedDiff, startupOK = j.project(startup, targets)
		}
		if !runningOK || !startupOK {
			return errors.New(rollbackConfigConflict)
		}
		if len(cmds) == 0 {
			if len(savedDiff) == 0 {
				return nil
			}
			// Re-read and compare immediately before saving the whole configuration.
			// save itself subsequently verifies convergence of the two native views.
			confirmed, err := e.readConfig(ctx)
			if err != nil || !confirmed.complete() || confirmed.routeStateKey() != running.routeStateKey() ||
				confirmed.nonRouteCanonical() != running.nonRouteCanonical() {
				return errors.New(rollbackConfigConflict)
			}
			if err := e.save(ctx); err != nil {
				return errors.New("Не удалось сохранить восстановленные маршруты в Keenetic. Повторите восстановление.")
			}
			restored, saved, err := e.recoverySnapshots(ctx)
			if err != nil {
				return err
			}
			if !j.matches(restored) || !j.matches(saved) {
				return errors.New(rollbackConfigConflict)
			}
			return nil
		}
		if len(cmds) > verifyBatchSize {
			cmds = cmds[:verifyBatchSize]
		}
		if _, err := e.runCommands(ctx, cmds, 10*time.Second); err != nil {
			return errors.New("Keenetic не завершил восстановление маршрутов. Повторите восстановление.")
		}
		// A successful CLI response must move the observed state. In particular,
		// an accepted-but-ignored command must not produce an endless retry loop.
		after, err := e.readConfig(ctx)
		if err != nil || !after.complete() || after.routeStateKey() == running.routeStateKey() {
			return errors.New("Keenetic ещё не подтвердил изменения. Повторите восстановление.")
		}
	}
}

func (j *rollbackJournal) matchesStartup(snap *rcSnapshot) bool {
	if j.StartupSHA == "" {
		return j.matches(snap)
	}
	return snap.complete() && sha256Hex([]byte(snap.routeStateKey())) == j.StartupSHA && sha256Hex([]byte(snap.nonRouteCanonical())) == j.StartupConfigSHA
}

func (j *rollbackJournal) matches(snap *rcSnapshot) bool {
	return snap.complete() && sha256Hex([]byte(snap.routeStateKey())) == j.RoutesSHA && sha256Hex([]byte(snap.nonRouteCanonical())) == j.ConfigSHA
}

func (e *engine) rollbackFiles(id, op string) []string {
	cat := e.catalogDir(id)
	paths := []string{e.globalRegistryFile(), e.registryFile(id), e.stateFile(id), filepath.Join(cat, "export-plan.json")}
	if op == "sync" {
		return append(paths, filepath.Join(cat, "keenetic-routes.bat"), filepath.Join(cat, "router-export-result.json"))
	}
	return append(paths, filepath.Join(cat, "router-delete-result.json"))
}

func (e *engine) loadRollbackFiles(dir, id, op string) (*fileBackup, error) {
	original := filepath.Join(dir, "original")
	b := &fileBackup{files: map[string][]byte{}}
	for _, path := range e.rollbackFiles(id, op) {
		name := filepath.Base(filepath.Dir(path)) + "-" + filepath.Base(path)
		data, err := platform.ReadRegularNoFollow(filepath.Join(original, name))
		absence, missing := platform.ReadRegularNoFollow(filepath.Join(original, name+".missing"))
		switch {
		case err == nil && errors.Is(missing, os.ErrNotExist):
			b.files[path] = data
		case errors.Is(err, os.ErrNotExist) && missing == nil && len(absence) == 0:
			b.files[path] = nil
		default:
			return nil, errors.New(rollbackEvidenceMissing)
		}
	}
	return b, nil
}

func (e *engine) recoverRollback(ctx context.Context, tx routeTransaction) error {
	id, op := str(tx.record, "bundleId"), str(tx.record, "operation")
	if tx.terminal && tx.record["webuiRollbackVerified"] != true {
		return errors.New(rollbackEvidenceMissing)
	}
	switch {
	case tx.directory:
		dir := filepath.Dir(tx.path)
		raw, err := platform.ReadRegularNoFollow(filepath.Join(dir, "recovery.json"))
		var j rollbackJournal
		if err != nil || json.Unmarshal(raw, &j) != nil || j.SchemaVersion != 1 || j.BundleID != id || j.Operation != op {
			return errors.New(rollbackEvidenceMissing)
		}
		if tx.terminal {
			if err := e.verifyNativeRollback(ctx, &j); err != nil {
				return err
			}
			return e.clearRollbackMarker(tx)
		}
		local, err := e.loadRollbackFiles(dir, id, op)
		if err != nil {
			return err
		}
		if err := e.restoreNativeRollback(ctx, &j); err != nil {
			return err
		}
		if !local.restore() {
			return errors.New("Не удалось восстановить данные набора в BROray. Повторите восстановление.")
		}
	case op == "delete":
		if err := e.verifyLegacyDeleteRollback(ctx, tx); err != nil {
			return err
		}
		if tx.terminal {
			return e.clearRollbackMarker(tx)
		}
	default:
		return errors.New(rollbackEvidenceMissing)
	}
	if p, ok := e.readProgress(id); ok {
		p["phase"], p["running"], p["resumable"], p["canStop"] = "completed", false, false, false
		p["rolledBack"], p["success"], p["message"] = true, true, rollbackRestored
		p["updatedAt"], p["completedAt"] = stamp(), stamp()
		if err := writeObj(e.progressFile(id), p); err != nil {
			return errors.New("Не удалось сохранить результат восстановления. Повторите восстановление.")
		}
	}
	tx.record["phase"], tx.record["message"], tx.record["updatedAt"], tx.record["webuiRollbackVerified"] = "rolled_back", rollbackRestored, stamp(), true
	if err := writeObj(tx.path, tx.record); err != nil {
		return errors.New("Не удалось сохранить результат восстановления. Повторите восстановление.")
	}
	return e.clearRollbackMarker(tx)
}

func (e *engine) rollbackMarkerMatches(tx routeTransaction) bool {
	raw, err := platform.ReadRegularNoFollow(e.rollbackMarker())
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	marker, ok := decodeObjBytes(raw)
	work := tx.path
	if tx.directory && str(tx.record, "operation") == "sync" {
		work = filepath.Dir(tx.path)
	}
	return err == nil && ok && str(marker, "kind") == "routes-rollback-required" && str(marker, "work") == work
}

func (e *engine) clearRollbackMarker(tx routeTransaction) error {
	if !e.rollbackMarkerMatches(tx) {
		return errors.New(rollbackEvidenceMissing)
	}
	if err := platform.RemoveRegularNoFollow(e.rollbackMarker()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("Не удалось завершить восстановление. Повторите проверку.")
	}
	e.rollbackUncertain.Store(false)
	e.invalidateCache()
	return nil
}

func hRecoverRollback(e *engine, c *cgi.Req) (any, error) {
	if err := requestGuard(c); err != nil {
		return nil, err
	}
	h, held := e.lock.Current()
	markerOnly := !held && !e.lock.Ambiguous() && fileExists(e.rollbackMarker())
	if !h.BATRollbackPending() && !markerOnly {
		return nil, cgi.E(409, "ROUTES_ROLLBACK_NOT_PENDING", "Сейчас нет ожидающего восстановления маршрутов.")
	}
	txs, err := e.routeTransactions(h.RouteRollback, false)
	if err != nil || len(txs) != 1 || !validBundleID(str(txs[0].record, "bundleId")) || !e.rollbackMarkerMatches(txs[0]) ||
		h.RouteRollback != "" && h.RouteRollback != txs[0].name {
		return nil, cgi.E(409, "ROUTES_ROLLBACK_EVIDENCE_MISSING", rollbackEvidenceMissing)
	}
	if markerOnly {
		// Earlier scheduler versions could leave a BAT marker without an
		// owner. Claim the idle fence without clearing anyone else's state.
		id := str(txs[0].record, "bundleId")
		release, ok := e.lock.TryAcquire("routes", "rollback:recover", id)
		if !ok {
			return nil, cgi.E(409, "ROUTES_OPERATION_BUSY", msgBusy)
		}
		defer release()
		if !fileExists(e.rollbackMarker()) || !e.rollbackMarkerMatches(txs[0]) || !e.rollbackBlocked() {
			return nil, cgi.E(409, "ROUTES_ROLLBACK_EVIDENCE_MISSING", rollbackEvidenceMissing)
		}
		if err := e.lock.MarkPending(false); err != nil {
			return nil, cgi.E(409, "ROUTES_ROLLBACK_UNCONFIRMED", rollbackEvidenceMissing)
		}
		h, _ = e.lock.Current()
	}
	ref := txs[0].name
	finish, ok := e.lock.BeginRouteRollback(h, ref)
	if !ok {
		return nil, cgi.E(409, "ROUTES_OPERATION_BUSY", msgBusy)
	}
	defer finish(false)
	current, err := e.routeTransactions(ref, false)
	if err != nil || len(current) != 1 || current[0].name != ref || !e.rollbackMarkerMatches(current[0]) {
		return nil, cgi.E(409, "ROUTES_ROLLBACK_EVIDENCE_MISSING", rollbackEvidenceMissing)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.R.Context()), jobDeadline)
	defer cancel()
	if e.queue != nil {
		op := e.queue.StartOperation("", "route_operation", "rollback:recover", "USER", "protected", "")
		op.Phase("working")
		defer func() { op.Finish(err) }()
	}
	err = e.recoverRollback(ctx, current[0])
	if err != nil {
		return nil, cgi.E(409, "ROUTES_ROLLBACK_UNCONFIRMED", err.Error())
	}
	if !finish(true) {
		err = errors.New("Маршруты проверены, но блокировка Keenetic ещё не снята. Обновите состояние.")
		return nil, cgi.E(409, "ROUTES_ROLLBACK_UNCONFIRMED", err.Error())
	}
	return obj{"message": rollbackRestored}, nil
}

// Older delete records lack the submitted routes and original local bytes.
// The two saved ownership registries plus all exact owned routes in startup
// suffice to restore a partial running-only delete. Never guess missing routes
// in startup or save a legacy transaction over someone's configuration.
func (e *engine) verifyLegacyDeleteRollback(ctx context.Context, tx routeTransaction) error {
	id := str(tx.record, "bundleId")
	if !tx.terminal && str(tx.record, "phase") != "checked" && str(tx.record, "phase") != "deleting" {
		return errors.New(rollbackEvidenceMissing)
	}
	bundle, ok := readObj(e.registryFile(id))
	global, okGlobal := readObj(e.globalRegistryFile())
	state, okState := readObj(e.stateFile(id))
	bundleVersion, stateVersion := str(sub(bundle, "installedVersion"), "contentSha256"), str(sub(state, "installedVersion"), "contentSha256")
	keys := strList(bundle["managedRouteKeys"])
	if !ok || !okGlobal || !okState || str(bundle, "bundleId") != id || bundleVersion == "" || bundleVersion != stateVersion || len(keys) == 0 {
		return errors.New(rollbackEvidenceMissing)
	}
	owned := map[string]obj{}
	for _, entry := range anyList(global["routes"]) {
		route, _ := entry.(obj)
		if str(route, "key") == "" {
			continue
		}
		if _, exists := owned[str(route, "key")]; exists {
			return errors.New(rollbackEvidenceMissing)
		}
		owned[str(route, "key")] = route
	}
	running, startup, err := e.recoverySnapshots(ctx)
	if err != nil {
		return err
	}
	base := &baseline{routes: startup.routeStateKey(), nonRoute: startup.nonRouteCanonical()}
	j := newRollbackJournal(id, "delete", e.managedInterface(), base)
	for _, key := range keys {
		m := owned[key]
		r := registryRoute(m)
		owners := strList(m["owners"])
		if !slices.Contains(owners, id) || !validRollbackRoute(r, j.Interface) || m["managed"] != true || m["createdByBROray"] != true ||
			!routeBatchConverged(startup, true, []planRoute{r}) || (len(owners) > 1 && !routeBatchConverged(running, true, []planRoute{r})) {
			return errors.New(rollbackEvidenceMissing)
		}
		if len(owners) == 1 {
			j.Deleted = append(j.Deleted, r)
		}
	}
	targets, ok := j.targets()
	cmds, valid := j.project(running, targets)
	if !ok || !valid || tx.terminal && len(cmds) != 0 {
		return errors.New(rollbackConfigConflict)
	}
	for start := 0; start < len(cmds); start += verifyBatchSize {
		end := min(start+verifyBatchSize, len(cmds))
		// The persisted configuration is the only trusted before-image here.
		// Never save: a legacy rollback can restore running to that image only.
		if _, err := e.runCommands(ctx, cmds[start:end], 10*time.Second); err != nil {
			return errors.New("Keenetic не завершил восстановление маршрутов. Повторите восстановление.")
		}
		run, saved, err := e.recoverySnapshots(ctx)
		if err != nil {
			return err
		}
		if _, ok := j.project(run, targets); !ok || !j.matches(saved) {
			return errors.New(rollbackConfigConflict)
		}
	}
	return e.verifyNativeRollback(ctx, j)
}

func (e *engine) verifyNativeRollback(ctx context.Context, j *rollbackJournal) error {
	run, saved, err := e.recoverySnapshots(ctx)
	if err != nil {
		return err
	}
	if !j.matches(run) || !j.matchesStartup(saved) {
		return errors.New(rollbackConfigConflict)
	}
	return nil
}
