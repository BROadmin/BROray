package xray

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInterruptionLogWindowAndRedaction(t *testing.T) {
	incident := time.Date(2026, 12, 7, 17, 44, 49, 0, time.UTC)
	from, through := incident.Add(-30*time.Second), incident.Add(30*time.Second)
	data := `2026/12/07 17:44:10.123 [Warning] ignored
2026/12/07 17:44:49.023 accepted tcp:private.example:443 [proxy-in -> proxy] UUID=never-return
2026/12/07 17:44:50 accepted tcp:private.example:443 [socks-in >> broray-reserve-selected-value]
2026/12/07 17:44:51 accepted tcp:private.example:443 [socks-in >> broray-reserve-blocked]
2026/12/07 17:45:20.001 [Warning] ignored`
	report := summarizeInterruptionLog("xray-access", []byte(data), nil, time.UTC, from, through)
	if report.Coverage != "spans-window" || report.Count != 3 || len(report.Events) != 3 ||
		report.Events[0].Route != "vpn" || report.Events[1].Route != "reserve" || report.Events[2].Route != "blocked" {
		t.Fatalf("unexpected report: %+v", report)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"private.example", "never-return", "selected-value", "proxy-in"} {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("private log data exported: %s", value)
		}
	}
	stale := summarizeInterruptionLog("xray-error", []byte("2026/12/07 15:58:32.478 connection reset"), nil, time.UTC, from, through)
	if stale.Coverage != "before-window" || stale.Count != 0 || stale.Last == nil {
		t.Fatalf("old journal reported current: %+v", stale)
	}
	missing := summarizeInterruptionLog("xray-error", nil, errors.New("private schedule path"), time.UTC, from, through)
	if missing.Coverage != "unavailable" || missing.Last != nil {
		t.Fatalf("missing journal reported current: %+v", missing)
	}
}

func TestInterruptionRouterClockAndBound(t *testing.T) {
	incident := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	local := time.FixedZone("router", -5*60*60)
	at, _ := interruptionTimestamp("Dec 31 19:59:58 ndm: link is down", local, incident)
	if want := incident.Add(-2 * time.Second); !at.Equal(want) {
		t.Fatalf("unexpected UTC near New Year's eve: %v, want %v", at, want)
	}
	if at, _ := interruptionTimestamp("Dec 31 19:59:58 ndm: link is down", nil, incident); !at.IsZero() {
		t.Fatal("local clock guessed without a known offset")
	}
	moment := time.Date(2026, 12, 7, 18, 24, 5, 0, time.UTC)
	native := []byte("I [Dec  7 21:24:05] ndm: link is down\nW [Dec  7 21:24:06] ndm: DNS timeout")
	mapped := summarizeInterruptionLog("keenetic", native, nil, time.FixedZone("Moscow", 3*3600), moment.Add(-time.Second), moment.Add(2*time.Second))
	if mapped.Count != 2 || mapped.Events[0].Kind != "link-state" || !mapped.Events[0].At.Equal(moment) {
		t.Fatalf("native Keenetic timestamp prefix was not recognized: %+v", mapped)
	}
	data := strings.Repeat("2026-01-01T04:00:00+0300 SERVER_AUTO_SWITCH_FAILOVER=switched FROM=private TO=private\n", 31)
	report := summarizeInterruptionLog("server-switch", []byte(data), nil, time.UTC, incident.Add(-time.Second), incident.Add(time.Second))
	if report.Count != 31 || len(report.Events) != interruptionEvents || report.Events[0].Kind != "server-switched" {
		t.Fatalf("unexpected event cap: %+v", report)
	}
}

func TestInterruptionTailDoesNotFollowLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "error.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", interruptionTail)+"\nlast line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := interruptionReadTail(path)
	if err != nil || string(data) != "last line\n" {
		t.Fatalf("unexpected tail: %q, %v", data, err)
	}
	link := filepath.Join(dir, "access.log")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := interruptionReadTail(link); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestInterruptionUsesDiagnosticsCGI(t *testing.T) {
	h := newHarness(t, false)
	const endpoint = "/api/xray/diagnostics.cgi?"
	bad := h.call(http.MethodGet, endpoint+"interruptionAt=bad&ingress=socks", "")
	if bad.Status != http.StatusBadRequest || bad.Error.Code != "XRAY_INTERRUPTION_INVALID" {
		t.Fatalf("bad time accepted: %+v", bad)
	}
	stamp := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Second)
	data := stamp.Format(time.RFC3339) + " from address accepted tcp:example.invalid:443 [test -> proxy]\n"
	if err := os.WriteFile(filepath.Join(h.d.Root.Logs(), "access.log"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	response := h.call(http.MethodGet, endpoint+"interruptionAt="+url.QueryEscape(stamp.Format(time.RFC3339))+"&ingress=proxyn", "")
	if !response.Success || response.Status != http.StatusOK || response.Data["reportedIngress"] != "proxyn" {
		t.Fatalf("unexpected CGI response: %+v", response)
	}
	sources, _ := response.Data["sources"].([]any)
	if len(sources) != 4 {
		t.Fatalf("expected four log sources: %+v", sources)
	}
	access, _ := sources[0].(map[string]any)
	if access["count"] != float64(1) || access["coverage"] != "partial-window" {
		t.Fatalf("unexpected access diagnostics: %+v", access)
	}
}
