package xray

import (
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR2RotatedStreamIncident(t *testing.T) {
	h := newHarness(t, false)
	ts := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	day := ts.Format("2006/01/02 15:04:05")
	p := filepath.Join(h.d.Root.Logs(), "xray.log")
	if err := os.WriteFile(p, []byte(ts.Add(time.Minute).Format(time.RFC3339)+" restarted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p + ".1.gz")
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	if _, err = zw.Write([]byte(day + " connection reset private.invalid\n" + strings.Repeat(day+" protocol error: received DATA after END_STREAM\n", 2500))); err != nil {
		t.Fatal(err)
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(p+".1.gz", p+".2.gz"); err != nil {
		t.Fatal(err)
	}
	response := h.call(http.MethodGet, "/api/xray/diagnostics.cgi?interruptionAt="+url.QueryEscape(ts.Format(time.RFC3339))+"&ingress=socks", "")
	if !response.Success {
		t.Fatal("diagnostics request failed")
	}
	sources, _ := response.Data["sources"].([]any)
	for _, raw := range sources {
		src, _ := raw.(map[string]any)
		if src["source"] != "xray-stdout" {
			continue
		}
		out, _ := json.Marshal(src)
		if src["count"] != float64(2501) || !strings.Contains(string(out), "connection-closed") || !strings.Contains(string(out), "http2-after-end-stream") || !strings.Contains(string(out), "\"occurrences\":2500") || strings.Contains(string(out), "private.invalid") {
			t.Fatalf("lost burst, older failure, or exposed data: %s", out)
		}
		return
	}
	t.Fatal("missing xray stdout")
}

func TestR2StreamBoundsAndGaps(t *testing.T) {
	p := filepath.Join(t.TempDir(), "xray.log")
	day := "2026/12/26 08:00:"
	line := " protocol error: received DATA after END_STREAM\n"
	live := day + "00" + line + day + "02" + line + day + "05" + line
	if e := os.WriteFile(p, []byte(live), 0600); e != nil {
		t.Fatal(e)
	}
	f, e := os.Create(p + ".2.gz")
	if e != nil {
		t.Fatal(e)
	}
	gz := gzip.NewWriter(f)
	if _, e = gz.Write([]byte(strings.Repeat("x", int(logLimits["xray.log"])+1))); e != nil {
		t.Fatal(e)
	}
	if e = gz.Close(); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(p+".1.gz", []byte("broken"), 0600); e != nil {
		t.Fatal(e)
	}
	data, partial, e := interruptionStdout(p)
	if !partial || e != nil || string(data) != live {
		t.Fatal("damaged or oversized archive accepted or live evidence lost", e)
	}
	at := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	s := summarizeInterruptionLog("xray-stdout", data, e, time.UTC, at, at.Add(30*time.Second))
	if s.Count != 3 || len(s.Events) != 2 || s.Events[0].Occurrences != 2 || s.Events[0].LastAt == nil || !s.Events[0].LastAt.Equal(at.Add(2*time.Second)) || !s.Events[1].At.Equal(at.Add(5*time.Second)) {
		t.Fatal("invalid burst boundary", s)
	}
}
