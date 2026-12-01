package ops

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/update"
)

type updateScheduleRun struct {
	Revision    string             `json:"revision"`
	CheckedAt   time.Time          `json:"checkedAt"`
	Check       update.CheckResult `json:"check"`
	CheckError  string             `json:"checkError,omitempty"`
	Reason      string             `json:"reason,omitempty"`
	OperationID string             `json:"operationId,omitempty"`
	LaunchAt    time.Time          `json:"launchAt"`
}

func (a *area) scheduleRunPath() string {
	return filepath.Join(a.d.Root.State(), "auto-update-check.v1.json")
}

func (a *area) readScheduleRun(revision string) updateScheduleRun {
	var status updateScheduleRun
	raw, err := platform.ReadRegularNoFollow(a.scheduleRunPath())
	if err != nil || json.Unmarshal(raw, &status) != nil || status.Revision != revision {
		return updateScheduleRun{Revision: revision}
	}
	return status
}

func (a *area) runUpdateSchedule(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() == nil && a.d.Queue != nil && a.d.Queue.WorkerRunning() {
			a.updateScheduleCycle(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *area) updateScheduleCycle(ctx context.Context) {
	settings, err := update.ReadSchedule(a.d.Root)
	if err != nil || settings.Mode == update.ScheduleOff {
		return
	}
	status := a.readScheduleRun(settings.Revision)
	previousReason, previousTarget := status.Reason, status.Check.Latest
	prior, _ := json.Marshal(status)
	defer func() {
		raw, _ := json.Marshal(status)
		if string(prior) == string(raw) {
			return
		}
		if err := platform.WriteFileAtomicNoFollow(a.scheduleRunPath(), raw, 0600); err != nil {
			a.d.Log.Printf("scheduled update status: %v", err)
		}
		if status.Reason != previousReason || status.Check.Latest != previousTarget {
			a.d.Log.Printf("scheduled update target=%q status=%q operation=%q", status.Check.Latest, status.Reason, status.OperationID)
		}
	}()
	if a.d.Queue.Paused() {
		status.Reason = "automation-paused"
		return
	}
	cfg, err := platform.LoadConfig(a.d.Root)
	if err != nil {
		status.Reason = "channel-unconfirmed"
		return
	}
	source, err := update.SourceFrom(cfg, "")
	if err != nil || source.Channel != "stable" {
		status.Reason = "stable-required"
		return
	}
	var day string
	if settings.Mode == update.ScheduleInstall {
		var reason string
		if day, reason = a.scheduleDay(ctx, settings); day == "" {
			status.Reason = reason
			return
		}
	}
	a.refreshScheduleCheck(ctx, settings, source, &status)
	if status.CheckError != "" {
		status.Reason = status.CheckError
		return
	}
	if !status.Check.UpdateAvailable || !update.NewerReleaseNumber(status.Check.Latest, app.Version) {
		status.Reason = "no-new-release"
		return
	}
	if settings.Mode == update.ScheduleCheck {
		status.Reason = "available"
		return
	}
	if err := update.CheckScheduleAttempt(a.d.Root, status.Check.Latest); err != nil {
		status.Reason = update.Code(err)
		return
	}
	if status.Check.UpdateSpace == nil || status.Check.UpdateSpace.Status != "available" {
		status.Reason = update.ErrSpaceRequired
		return
	}
	if age := a.now().Sub(status.LaunchAt); age >= 0 && age < 2*time.Minute && status.OperationID != "" {
		return
	}
	if current, reason := a.scheduleDay(ctx, settings); current != day {
		status.Reason = reason
		if status.Reason == "" {
			status.Reason = "waiting-for-window"
		}
		return
	}
	a.startScheduledUpdate(ctx, settings, day, &status)
}

func (a *area) scheduleDay(ctx context.Context, settings update.ScheduleSettings) (string, string) {
	clockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	civil, err := a.updater.clock(clockCtx)
	if err != nil || clockCtx.Err() != nil || civil.Year() < update.MinClockYear {
		return "", update.ErrClockUnset
	}
	if day := settings.ActiveDay(civil); day != "" {
		return day, ""
	}
	return "", "waiting-for-window"
}

func (a *area) refreshScheduleCheck(ctx context.Context, settings update.ScheduleSettings, source update.Source, status *updateScheduleRun) {
	interval := 24 * time.Hour
	if settings.Mode == update.ScheduleInstall {
		interval = 5 * time.Minute
	}
	if status.CheckError != "" {
		interval = time.Minute
	}
	now := a.now()
	age := now.Sub(status.CheckedAt)
	if age >= 0 && age < interval && (status.CheckError != "" ||
		(status.Check.Current == app.Version && status.Check.URL == source.URL && now.Before(status.Check.ExpiresAt))) {
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	checked, err := a.updater.fetcher.Check(fetchCtx, source, now)
	status.CheckedAt, status.CheckError = a.now().UTC(), ""
	status.Check = update.CheckResult{}
	if err == nil {
		err = checked.Manifest.CheckTime(status.CheckedAt)
	}
	if err != nil {
		status.CheckError = update.Code(err)
		if status.CheckError == "" {
			status.CheckError = update.ErrCheckFailed
		}
		return
	}
	result := update.Summarize(checked, app.Version, update.Platform(), status.CheckedAt)
	if result.UpdateAvailable && update.NewerReleaseNumber(result.Latest, app.Version) {
		if rel, artifact, err := checked.Manifest.Target(app.Version, result.Latest, result.Platform, false); err == nil {
			result.UpdateSpace = update.InspectArtifactSpace(a.d.Root, artifact, rel.Version, false)
		}
	}
	status.Check = result
	status.CheckError = result.ProblemCode
	// This summary feeds only schedule status. A manual confirmation uses its
	// own signed observation and cannot silently adopt a later background check.
}

func (a *area) startScheduledUpdate(ctx context.Context, settings update.ScheduleSettings, day string, status *updateScheduleRun) {
	if ctx.Err() != nil || a.d.Queue.Paused() || a.d.Queue.HasLiveWork() || a.page.running() || a.d.Lock.Busy() {
		status.Reason = update.ErrBusy
		return
	}
	for _, path := range []string{a.d.Root.LauncherLock(), a.d.Root.InstallerLock()} {
		if held, err := platform.HeldChecked(path); held || err != nil {
			status.Reason = update.ErrBusy
			return
		}
	}
	if registered, _ := a.layout(); !registered {
		status.Reason = "UPDATE_LAYOUT_INVALID"
		return
	}
	release, ok := a.d.Lock.TryAcquire("system", "update", "")
	if !ok {
		status.Reason = update.ErrBusy
		return
	}
	current, err := update.ReadSchedule(a.d.Root)
	if err != nil || current.Revision != settings.Revision || a.d.Queue.Paused() || a.d.Queue.HasLiveWork() || ctx.Err() != nil {
		release()
		status.Reason = update.ErrScheduleChanged
		return
	}
	status.OperationID = a.pageOperationID("update")
	status.LaunchAt = a.now().UTC()
	args := []string{"launcher", "apply", "--channel", "stable", "--version", status.Check.Latest,
		"--expected-manifest-sha256", status.Check.ManifestSHA256, "--scheduled-revision", settings.Revision,
		"--scheduled-day", day, "--operation-id", status.OperationID}
	if !a.startDetached(status.OperationID, "update", args, a.d.Root.LauncherLock(),
		"Автообновление BROray до версии "+status.Check.Latest+" принято. Загрузчик повторно проверит Stable и расписание.", release) {
		status.Reason = "UPDATER_START_FAILED"
		return
	}
	status.Reason = "started"
}
