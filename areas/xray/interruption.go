package xray

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/keenetic"
	"golang.org/x/sys/unix"
)

const (
	interruptionWindow = 30 * time.Second
	interruptionTail   = 96 << 10
	interruptionEvents = 24
)

type interruptionEvent struct {
	At    time.Time `json:"at"`
	Kind  string    `json:"kind"`
	Route string    `json:"route,omitempty"`
}

type interruptionLog struct {
	Source   string              `json:"source"`
	Coverage string              `json:"coverage"`
	First    *time.Time          `json:"first,omitempty"`
	Last     *time.Time          `json:"last,omitempty"`
	Count    int                 `json:"count"`
	Events   []interruptionEvent `json:"events"`
}

func (s *service) handleInterruption(c *cgi.Req) (any, error) {
	q := c.R.URL.Query()
	at, err := time.Parse(time.RFC3339Nano, q.Get("interruptionAt"))
	now := time.Now().UTC()
	path := q.Get("ingress")
	if err != nil || at.Before(now.Add(-24*time.Hour)) || at.After(now.Add(5*time.Second)) ||
		(path != "proxyn" && path != "socks" && path != "unknown") {
		return nil, cgi.E(400, "XRAY_INTERRUPTION_INVALID", "Укажите путь и время обрыва за последние 24 часа.")
	}
	at = at.UTC()
	from, through := at.Add(-interruptionWindow), at.Add(interruptionWindow)
	if through.After(now) {
		through = now
	}
	ctx := c.R.Context()
	logs := s.d.Root.Logs()
	sources := make([]interruptionLog, 0, 4)
	for _, source := range []struct{ id, file string }{
		{"xray-access", "access.log"}, {"xray-error", "error.log"}, {"server-switch", "server-auto-switch.log"},
	} {
		data, err := interruptionReadTail(filepath.Join(logs, source.file))
		sources = append(sources, summarizeInterruptionLog(source.id, data, err, time.UTC, from, through))
	}
	sources = append(sources, keeneticInterruptionLog(ctx, from, through))
	status := s.statusCached(ctx)
	socks, _ := status["socks"].(map[string]any)
	return map[string]any{
		"reportedIngress": path, "incidentAt": at, "from": from, "through": through, "collectedAt": time.Now().UTC(),
		"currentRuntime": map[string]any{"running": status["running"], "pid": status["pid"],
			"configSha256": status["configSha256"], "socksActive": socks["active"]},
		"sources": sources,
	}, nil
}

func keeneticInterruptionLog(ctx context.Context, from, through time.Time) interruptionLog {
	ndmc := keenetic.NewNDMC()
	ndmc.Timeout = 2 * time.Second
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := ndmc.RecentSystemLog(ctx)
	var local *time.Location
	if err == nil {
		before := time.Now().UTC()
		if civil, err := ndmc.ConfirmedLocalTime(ctx); err == nil {
			offset := civil.Sub(before).Round(time.Minute)
			if offset >= -14*time.Hour && offset <= 14*time.Hour {
				local = time.FixedZone("Keenetic", int(offset/time.Second))
			}
		}
	}
	log := summarizeInterruptionLog("keenetic", data, err, local, from, through)
	if err == nil && local == nil && log.Coverage == "no-timestamps" && len(data) != 0 {
		log.Coverage = "clock-unconfirmed"
	}
	return log
}

func interruptionReadTail(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	skip := max(0, info.Size()-interruptionTail)
	data, err := io.ReadAll(io.NewSectionReader(f, skip, interruptionTail))
	if skip > 0 {
		_, remaining, _ := strings.Cut(string(data), "\n")
		data = []byte(remaining)
	}
	return data, err
}

func summarizeInterruptionLog(source string, data []byte, readErr error, local *time.Location, from, through time.Time) interruptionLog {
	log := interruptionLog{Source: source, Coverage: "unavailable", Events: []interruptionEvent{}}
	if readErr != nil {
		return log
	}
	var first, last time.Time
	for line := range strings.SplitSeq(string(data), "\n") {
		at, message := interruptionTimestamp(line, local, through)
		if at.IsZero() {
			continue
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if at.After(last) {
			last = at
		}
		if at.Before(from) || at.After(through) {
			continue
		}
		kind, route := interruptionKind(source, message)
		if kind == "" {
			continue
		}
		log.Count++
		if len(log.Events) == interruptionEvents {
			copy(log.Events, log.Events[1:])
			log.Events = log.Events[:len(log.Events)-1]
		}
		log.Events = append(log.Events, interruptionEvent{At: at, Kind: kind, Route: route})
	}
	if first.IsZero() {
		log.Coverage = "no-timestamps"
		return log
	}
	log.First, log.Last = &first, &last
	switch {
	case last.Before(from):
		log.Coverage = "before-window"
	case first.After(through):
		log.Coverage = "after-window"
	case !first.After(from) && !last.Before(through):
		log.Coverage = "spans-window"
	default:
		log.Coverage = "partial-window"
	}
	return log
}

func interruptionTimestamp(line string, local *time.Location, anchor time.Time) (time.Time, string) {
	line = strings.TrimLeft(line, " \t")
	if len(line) > 3 && line[0] >= 'A' && line[0] <= 'Z' && line[1:3] == " [" {
		// Keenetic prefixes native syslog entries with severity, for example I [Dec  7 ...].
		line = line[3:]
	}
	first, rest, _ := strings.Cut(line, " ")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05-0700"} {
		if at, err := time.Parse(layout, first); err == nil {
			return at.UTC(), rest
		}
	}
	if local == nil {
		return time.Time{}, ""
	}
	if len(first) == 10 {
		clock, msg, _ := strings.Cut(rest, " ")
		for _, layout := range []string{"2006/01/02 15:04:05", "2006-01-02 15:04:05"} {
			if at, err := time.ParseInLocation(layout, first+" "+clock, local); err == nil {
				return at.UTC(), msg
			}
		}
	}
	if len(line) >= 15 {
		const layout = "2006 Jan _2 15:04:05"
		prefix := anchor.In(local).Format("2006") + " " + line[:15]
		if at, err := time.ParseInLocation(layout, prefix, local); err == nil {
			if at.After(anchor.Add(24 * time.Hour)) {
				at = at.AddDate(-1, 0, 0)
			}
			return at.UTC(), line[15:]
		}
	}
	return time.Time{}, ""
}

func interruptionKind(source, text string) (string, string) {
	text = strings.ToLower(text)
	if source == "xray-access" {
		if !strings.HasPrefix(text, "accepted ") && !strings.Contains(text, " accepted ") {
			return "", ""
		}
		out := strings.LastIndex(text, " -> ")
		if out < 0 {
			out = strings.LastIndex(text, " >> ")
		}
		route := "unknown"
		if out >= 0 {
			tag, _, ok := strings.Cut(text[out+4:], "]")
			switch {
			case !ok:
			case tag == "proxy":
				route = "vpn"
			case tag == "direct" || tag == "broray-direct":
				route = "direct"
			case tag == "block" || tag == "broray-deny" || tag == "broray-reserve-blocked":
				route = "blocked"
			case strings.HasPrefix(tag, "broray-reserve-"):
				route = "reserve"
			}
		}
		return "connection-accepted", route
	}
	switch {
	case strings.Contains(text, "server_auto_switch_failover=switched"):
		return "server-switched", ""
	case strings.Contains(text, "server_auto_switch_") || strings.Contains(text, "reserve_switch_"):
		return "server-selection", ""
	case strings.Contains(text, "timed out") || strings.Contains(text, "timeout") || strings.Contains(text, "deadline exceeded"):
		return "timeout", ""
	case strings.Contains(text, "connection reset") || strings.Contains(text, "broken pipe") || strings.Contains(text, "connection closed"):
		return "connection-closed", ""
	case strings.Contains(text, "link is down") || strings.Contains(text, "link is up") || strings.Contains(text, "link down"):
		return "link-state", ""
	case strings.Contains(text, "dns") || strings.Contains(text, "resolver"):
		return "dns", ""
	case strings.Contains(text, "restarted") || strings.Contains(text, "xray started") || strings.Contains(text, "xray stopped"):
		return "restart", ""
	default:
		return "", ""
	}
}
