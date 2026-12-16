package dns

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func (h *harness) installSingleForAuto() error {
	request := map[string]any{"serverIds": []string{"google-primary"}}
	test := h.call("POST", "/api/routes/dot-test.cgi", request, nil)
	if !test.Success {
		return fmt.Errorf("test failed: %v", test.Error)
	}
	applied := h.call("POST", "/api/routes/dot-apply.cgi", map[string]any{"serverId": "google-primary", "change": "install"}, nil)
	if !applied.Success {
		return fmt.Errorf("install failed: %v", applied.Error)
	}
	return nil
}

func mustAutoIDs(t *testing.T, s *service) []string {
	t.Helper()
	ids, ok := s.autoIDs()
	if !ok {
		t.Fatal("failed to read installed IDs")
	}
	return ids
}

func TestDotCardActionsKeepOtherRowsAndSelection(t *testing.T) {
	h := newHarness(t)
	h.k.dot = []string{"dns-proxy tls upstream 9.9.9.9 853 sni dns.quad9.net"}
	if err := h.installSingleForAuto(); err != nil {
		t.Fatal(err)
	}
	probed := make(map[string]bool)
	h.s.probe = func(_ context.Context, c catEntry) probeResult {
		probed[c.ID] = true
		return probeResult{OK: true, Status: "ok", EndEpoch: h.now.Unix()}
	}
	before, err := readMap(h.s.configPath())
	if err != nil {
		t.Fatal(err)
	}
	if tested := h.call("POST", "/api/routes/dot-test.cgi", map[string]any{"all": true}, nil); !tested.Success {
		t.Fatalf("check all failed: %v", tested.Error)
	}
	after, err := readMap(h.s.configPath())
	if err != nil || !jsonEqual(before, after) || len(probed) != len(catalog) ||
		!probed["dns-sb-primary"] || !probed["dns-sb-secondary"] {
		t.Fatalf("check all changed config or skipped a catalog row: %v %v", err, probed)
	}
	action := func(id, change string) resp {
		return h.call("POST", "/api/routes/dot-apply.cgi", map[string]any{"serverId": id, "change": change}, nil)
	}
	if r := action("dns-sb-primary", "install"); !r.Success {
		t.Fatal(r.Error)
	}
	if !equalStrings(mustAutoIDs(t, h.s), []string{"dns-sb-primary", "google-primary"}) {
		t.Fatal("adding one server replaced a previously installed entry")
	}
	if r := action("dns-sb-primary", "remove"); !r.Success {
		t.Fatal(r.Error)
	}
	if !equalStrings(mustAutoIDs(t, h.s), []string{"google-primary"}) ||
		!strings.Contains(strings.Join(h.k.dot, "\n"), "9.9.9.9") {
		t.Fatal("removing one server also changed a different entry")
	}
	h.expectErr(action("quad9", "remove"), 409, "DOT_SELECTOR_CONFLICT")
}
