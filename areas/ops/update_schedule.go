package ops

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
)

const (
	updateScheduleOff     = "off"
	updateScheduleCheck   = "check"
	updateScheduleInstall = "install"
)

type updateScheduleSettings struct {
	SchemaVersion int    `json:"schemaVersion"`
	Mode          string `json:"mode"`
	WindowStart   string `json:"windowStart"`
	WindowEnd     string `json:"windowEnd"`
	Revision      string `json:"revision"`
}

func (s updateScheduleSettings) valid() bool {
	if s.Mode != updateScheduleOff && s.Mode != updateScheduleCheck && s.Mode != updateScheduleInstall {
		return false
	}
	if s.WindowStart == "" && s.WindowEnd == "" {
		return s.Mode != updateScheduleInstall
	}
	start, startErr := time.Parse("15:04", s.WindowStart)
	end, endErr := time.Parse("15:04", s.WindowEnd)
	return startErr == nil && endErr == nil && start.Format("15:04") == s.WindowStart &&
		end.Format("15:04") == s.WindowEnd && !start.Equal(end)
}

func (a *area) updateSchedulePath() string {
	return filepath.Join(a.d.Root.Config(), "update-schedule.v1.json")
}

func (a *area) readUpdateSchedule() (updateScheduleSettings, error) {
	var s updateScheduleSettings
	raw, err := platform.ReadRegularNoFollow(a.updateSchedulePath())
	if errors.Is(err, fs.ErrNotExist) {
		return updateScheduleSettings{SchemaVersion: 1, Mode: updateScheduleOff, Revision: compat.SHA256Hex(nil)}, nil
	}
	if err != nil {
		return s, err
	}
	v, err := strictjson.Decode(raw)
	m, ok := v.(map[string]any)
	_, hasStart := m["windowStart"].(string)
	_, hasEnd := m["windowEnd"].(string)
	if err != nil || !ok || len(m) != 5 || !hasStart || !hasEnd || json.Unmarshal(raw, &s) != nil ||
		s.SchemaVersion != 1 || !updateManifestSHA256.MatchString(s.Revision) || !s.valid() {
		return updateScheduleSettings{}, errors.New("unconfirmed scheduled update settings")
	}
	return s, nil
}

func (a *area) handleUpdateSchedule(c *cgi.Req) {
	var next updateScheduleSettings
	var expected string
	write := c.R.Method == http.MethodPost
	if write {
		if !requireBROrayOrigin(c) {
			return
		}
		body, ok := brorayBody(c)
		if !ok {
			return
		}
		v, err := strictjson.Decode(body)
		m, ok := v.(map[string]any)
		next = updateScheduleSettings{SchemaVersion: 1}
		next.Mode, _ = m["mode"].(string)
		var hasStart, hasEnd bool
		next.WindowStart, hasStart = m["windowStart"].(string)
		next.WindowEnd, hasEnd = m["windowEnd"].(string)
		expected, _ = m["expectedRevision"].(string)
		if err != nil || !ok || len(m) != 4 || !hasStart || !hasEnd || !next.valid() || !updateManifestSHA256.MatchString(expected) {
			writeC(c.W, 400, cError("UPDATE_SCHEDULE_INVALID", "Проверьте режим и время начала и окончания окна обновления."))
			return
		}
	}

	a.updateScheduleMu.Lock()
	defer a.updateScheduleMu.Unlock()
	s, err := a.readUpdateSchedule()
	if err != nil {
		writeC(c.W, 503, cError("UPDATE_SCHEDULE_UNCONFIRMED", "Не удалось прочитать расписание обновлений."))
		return
	}
	if write {
		if s.Revision != expected {
			writeC(c.W, 409, cError("UPDATE_SCHEDULE_CHANGED", "Расписание уже изменилось. Обновите страницу и повторите действие."))
			return
		}
		next.Revision = s.Revision
		if next != s {
			next.Revision = compat.RandHex(32)
			raw, err := compat.Marshal(next)
			if err == nil {
				err = platform.WriteFileAtomicNoFollow(a.updateSchedulePath(), raw, 0600)
			}
			if err != nil {
				writeC(c.W, 503, cError("UPDATE_SCHEDULE_SAVE_FAILED", "Не удалось подтвердить сохранение расписания. Проверьте текущие настройки."))
				return
			}
			s = next
		}
	}
	writeC(c.W, 200, map[string]any{"ok": true, "mode": s.Mode, "windowStart": s.WindowStart, "windowEnd": s.WindowEnd, "revision": s.Revision})
}
