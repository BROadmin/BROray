package xray

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuditColdStatusSharesCoreVersionProbe(t *testing.T) {
	h := newHarness(t, true)
	dir := t.TempDir()
	starts, release := filepath.Join(dir, "starts"), filepath.Join(dir, "release")
	body := strings.Replace(fakeXray("26.10.31"), "version) echo", "version) printf 'start\\n' >> '"+starts+"'; while [ ! -f '"+release+"' ]; do sleep 0.01; done; echo", 1)
	if err := os.WriteFile(h.d.Root.XrayBinary(), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan map[string]any, 2)
	go func() { done <- h.s.statusCached(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(starts)
		if strings.Count(string(b), "start") > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	go func() { done <- h.s.statusCached(ctx) }()
	deadline = time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(starts)
		if strings.Count(string(b), "start") > 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case got := <-done:
			if got["version"] != "26.10.31" || got["configValid"] != true {
				t.Fatal("synthetic core not ready")
			}
		case <-ctx.Done():
			t.Fatal("no reply from the synthetic status read")
		}
	}
	b, err := os.ReadFile(starts)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(b), "start"); got != 1 {
		t.Fatalf("2 simultaneous cache misses executed %d independent Xray version processes", got)
	}
}
