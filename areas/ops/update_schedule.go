package ops

import (
	"net/http"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/internal/update"
)

func (a *area) handleUpdateSchedule(c *cgi.Req) {
	var schedule update.ScheduleSettings
	var err error
	if c.R.Method == http.MethodPost {
		if !requireBROrayOrigin(c) {
			return
		}
		body, ok := brorayBody(c)
		if !ok {
			return
		}
		v, decodeErr := strictjson.Decode(body)
		m, ok := v.(map[string]any)
		mode, _ := m["mode"].(string)
		start, hasStart := m["windowStart"].(string)
		end, hasEnd := m["windowEnd"].(string)
		expected, _ := m["expectedRevision"].(string)
		if decodeErr != nil || !ok || len(m) != 4 || !hasStart || !hasEnd {
			writeC(c.W, 400, cError(update.ErrScheduleInvalid, "Проверьте режим и время начала и окончания окна обновления."))
			return
		}
		schedule, err = update.SaveSchedule(a.d.Root, expected, update.ScheduleSettings{Mode: mode, WindowStart: start, WindowEnd: end})
	} else {
		schedule, err = update.ReadSchedule(a.d.Root)
		if err != nil {
			err = update.Errorf(update.ErrScheduleState, err, "Не удалось прочитать расписание обновлений.")
		}
	}
	if err != nil {
		code := update.Code(err)
		status := update.HTTPStatus(code)
		switch code {
		case update.ErrScheduleInvalid:
			status = 400
		case update.ErrScheduleChanged:
			status = 409
		}
		writeC(c.W, status, cError(code, update.Message(err)))
		return
	}
	status := a.readScheduleRun(schedule.Revision)
	writeC(c.W, 200, map[string]any{"ok": true, "mode": schedule.Mode, "windowStart": schedule.WindowStart,
		"windowEnd": schedule.WindowEnd, "revision": schedule.Revision, "reason": status.Reason,
		"availableVersion": status.Check.Latest, "lastCheckedAt": status.CheckedAt, "operationId": status.OperationID})
}
