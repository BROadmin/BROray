package update

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
)

const (
	ScheduleOff     = "off"
	ScheduleCheck   = "check"
	ScheduleInstall = "install"
	localMinute     = "15:04"
	localDay        = "2006-01-02"

	ErrScheduleInvalid = "UPDATE_SCHEDULE_INVALID"
	ErrScheduleChanged = "UPDATE_SCHEDULE_CHANGED"
	ErrScheduleClosed  = "UPDATE_SCHEDULE_WINDOW_CLOSED"
	ErrScheduleState   = "UPDATE_SCHEDULE_UNCONFIRMED"
	ErrScheduleAttempt = "UPDATE_SCHEDULE_ALREADY_ATTEMPTED"
)

type ScheduleSettings struct {
	SchemaVersion int    `json:"schemaVersion"`
	Mode          string `json:"mode"`
	WindowStart   string `json:"windowStart"`
	WindowEnd     string `json:"windowEnd"`
	Revision      string `json:"revision"`
}

func (s ScheduleSettings) Valid() bool {
	if s.Mode != ScheduleOff && s.Mode != ScheduleCheck && s.Mode != ScheduleInstall {
		return false
	}
	if s.WindowStart == "" && s.WindowEnd == "" {
		return s.Mode != ScheduleInstall
	}
	start, startErr := time.Parse(localMinute, s.WindowStart)
	end, endErr := time.Parse(localMinute, s.WindowEnd)
	return startErr == nil && endErr == nil && start.Format(localMinute) == s.WindowStart &&
		end.Format(localMinute) == s.WindowEnd && !start.Equal(end)
}

// ActiveDay identifies the local date on which the current window began.
func (s ScheduleSettings) ActiveDay(civil time.Time) string {
	if s.Mode != ScheduleInstall || civil.Year() < MinClockYear || !s.Valid() {
		return ""
	}
	minute := civil.Format(localMinute)
	if s.WindowStart < s.WindowEnd {
		if minute >= s.WindowStart && minute < s.WindowEnd {
			return civil.Format(localDay)
		}
	} else if minute >= s.WindowStart {
		return civil.Format(localDay)
	} else if minute < s.WindowEnd {
		return civil.AddDate(0, 0, -1).Format(localDay)
	}
	return ""
}

func schedulePath(root platform.Root) string {
	return filepath.Join(root.Config(), "update-schedule.v1.json")
}

func ReadSchedule(root platform.Root) (ScheduleSettings, error) {
	var s ScheduleSettings
	raw, err := platform.ReadRegularNoFollow(schedulePath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return ScheduleSettings{SchemaVersion: 1, Mode: ScheduleOff, Revision: fmt.Sprintf("%x", sha256.Sum256(nil))}, nil
	}
	if err != nil {
		return s, err
	}
	v, err := strictjson.Decode(raw)
	m, ok := v.(map[string]any)
	_, hasStart := m["windowStart"].(string)
	_, hasEnd := m["windowEnd"].(string)
	if err != nil || !ok || len(m) != 5 || !hasStart || !hasEnd || json.Unmarshal(raw, &s) != nil ||
		s.SchemaVersion != 1 || !shaRe.MatchString(s.Revision) || !s.Valid() {
		return ScheduleSettings{}, errors.New("unconfirmed scheduled update settings")
	}
	return s, nil
}

func lockSchedule(root platform.Root) (*platform.Lock, error) {
	l, err := platform.TryLockNoFollow(filepath.Join(root.Run(), "update-schedule.lock"))
	if errors.Is(err, platform.ErrLocked) {
		return nil, fail(ErrBusy, err, "Операция автообновления уже началась. Повторите сохранение позже.")
	}
	if err != nil {
		return nil, fail(ErrScheduleState, err, "Не удалось подтвердить состояние расписания.")
	}
	return l, nil
}

func SaveSchedule(root platform.Root, expected string, requested ScheduleSettings) (ScheduleSettings, error) {
	if !requested.Valid() || !shaRe.MatchString(expected) {
		return ScheduleSettings{}, fail(ErrScheduleInvalid, nil, "Проверьте режим и время начала и окончания окна обновления.")
	}
	l, err := lockSchedule(root)
	if err != nil {
		return ScheduleSettings{}, err
	}
	defer l.Release()
	current, err := ReadSchedule(root)
	if err != nil {
		return ScheduleSettings{}, fail(ErrScheduleState, err, "Не удалось прочитать расписание обновлений.")
	}
	if current.Revision != expected {
		return ScheduleSettings{}, fail(ErrScheduleChanged, nil, "Расписание уже изменилось. Обновите страницу и повторите действие.")
	}
	requested.SchemaVersion, requested.Revision = 1, expected
	if requested == current {
		// A preceding failed directory sync may have exposed a new entry.
		if err := syncScheduleDir(root.Config()); err != nil {
			return ScheduleSettings{}, fail(ErrScheduleState, err, "Не удалось подтвердить сохранение расписания.")
		}
		return current, nil
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return ScheduleSettings{}, fail(ErrScheduleState, err, "Не удалось подготовить новую редакцию расписания.")
	}
	requested.Revision = hex.EncodeToString(token[:])
	if err := writeScheduleFile(schedulePath(root), requested); err != nil {
		return ScheduleSettings{}, fail(ErrScheduleState, err, "Не удалось подтвердить сохранение расписания. Проверьте текущие настройки.")
	}
	return requested, nil
}

func syncScheduleDir(path string) error {
	dir, err := platform.OpenDirNoFollow(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func writeScheduleFile(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return platform.WriteFileAtomicNoFollow(path, raw, 0600)
}

func releaseNumber(version string) string {
	base, _, _ := strings.Cut(version, "-")
	return base
}

func NewerReleaseNumber(target, current string) bool {
	return ValidVersion(target) && ValidVersion(current) && CompareVersions(releaseNumber(target), releaseNumber(current)) > 0
}

type scheduleAttempt struct {
	Version        string    `json:"version"`
	ManifestSHA256 string    `json:"manifestSha256"`
	OperationID    string    `json:"operationId"`
	At             time.Time `json:"at"`
}

func scheduleAttemptPath(root platform.Root, target string) string {
	parts := strings.Split(releaseNumber(target), ".")
	for i, part := range parts {
		number, _ := strconv.Atoi(part)
		parts[i] = strconv.Itoa(number)
	}
	return filepath.Join(root.State(), "auto-update-attempt.v1-"+strings.Join(parts, ".")+".json")
}

// CheckScheduleAttempt suppresses another attempt at the same numeric release
// after rollback or restart. Absence of a confirmed receipt permits a first try.
func CheckScheduleAttempt(root platform.Root, target string) error {
	if !ValidVersion(target) {
		return fail(ErrScheduleInvalid, nil, "Некорректная версия автообновления.")
	}
	var attempt scheduleAttempt
	raw, err := platform.ReadRegularNoFollow(scheduleAttemptPath(root, target))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		_, err = strictjson.Decode(raw)
	}
	if err != nil || json.Unmarshal(raw, &attempt) != nil || !ValidVersion(attempt.Version) ||
		CompareVersions(releaseNumber(attempt.Version), releaseNumber(target)) != 0 ||
		!shaRe.MatchString(attempt.ManifestSHA256) || attempt.OperationID == "" || attempt.At.IsZero() {
		return fail(ErrScheduleState, err, "Не удалось подтвердить историю попыток автообновления.")
	}
	return fail(ErrScheduleAttempt, nil, "Повторная автоустановка этого выпуска заблокирована. Проверьте журнал или обновите BROray вручную.")
}

type ScheduledApply struct {
	Revision string
	Day      string
	Clock    func(context.Context) (time.Time, error)
}

func ScheduleClock(ctx context.Context) (time.Time, error) {
	return keenetic.NewNDMC().ConfirmedLocalTime(ctx)
}

func (o ApplyOptions) verifySchedule(ctx context.Context) error {
	binding := o.Scheduled
	day, err := time.Parse(localDay, binding.Day)
	if err != nil || day.Format(localDay) != binding.Day || o.Source.Channel != "stable" || o.Reinstall ||
		o.Recovery != nil || !shaRe.MatchString(binding.Revision) || !shaRe.MatchString(o.ExpectedManifestSHA256) ||
		!NewerReleaseNumber(o.Version, o.Current) || o.OperationID == "" {
		return fail(ErrScheduleInvalid, nil, "Автообновление принимает только подтверждённую новую версию Stable.")
	}
	cfg, err := platform.LoadConfig(o.Root)
	if err != nil {
		return fail(ErrScheduleState, err, "Не удалось подтвердить канал автообновления.")
	}
	if source, err := SourceFrom(cfg, ""); err != nil || source != o.Source {
		return fail(ErrScheduleChanged, err, "Канал обновлений изменился.")
	}
	settings, err := ReadSchedule(o.Root)
	if err != nil {
		return fail(ErrScheduleState, err, "Не удалось прочитать расписание обновлений.")
	}
	if settings.Mode != ScheduleInstall || settings.Revision != binding.Revision {
		return fail(ErrScheduleChanged, nil, "Расписание автообновления изменилось.")
	}
	clock := binding.Clock
	if clock == nil {
		clock = ScheduleClock
	}
	clockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	civil, err := clock(clockCtx)
	if err != nil || clockCtx.Err() != nil || civil.Year() < MinClockYear {
		return fail(ErrClockUnset, err, "Время роутера не подтверждено. Автообновление отложено.")
	}
	if settings.ActiveDay(civil) != binding.Day {
		return fail(ErrScheduleClosed, nil, "Окно автообновления закончилось или ещё не началось.")
	}
	return CheckScheduleAttempt(o.Root, o.Version)
}

// claimScheduleStart leaves a durable attempt receipt before exec. The caller
// releases the preference lock immediately after attempting to start the child.
func (o ApplyOptions) claimScheduleStart(ctx context.Context, checked *Checked, now func() time.Time) (func(), error) {
	l, err := lockSchedule(o.Root)
	if err != nil {
		return nil, err
	}
	confirmed := false
	defer func() {
		if !confirmed {
			_ = l.Release()
		}
	}()
	if err := syncScheduleDir(o.Root.Config()); err != nil {
		return nil, fail(ErrScheduleState, err, "Не удалось подтвердить сохранение расписания.")
	}
	if err := o.verifySchedule(ctx); err != nil {
		return nil, err
	}
	at := now()
	if err := checked.Manifest.CheckTime(at); err != nil {
		return nil, err
	}
	if err := writeScheduleFile(scheduleAttemptPath(o.Root, o.Version), scheduleAttempt{
		Version: o.Version, ManifestSHA256: checked.SHA256, OperationID: o.OperationID, At: at.UTC(),
	}); err != nil {
		return nil, fail(ErrScheduleState, err, "Не удалось сохранить подтверждение попытки автообновления.")
	}
	confirmed = true
	return func() { _ = l.Release() }, nil
}
