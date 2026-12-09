package routes

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type auditSettingsTransport func(*http.Request) (*http.Response, error)

func (f auditSettingsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAuditDisableAutoApplyDuringCatalogueRead(t *testing.T) {
	env, g := schedEnv(t)
	env.installBundle("telegram")
	env.setSchedule(6, true)
	g.addCommit(commit2, "2026-11-01T10:00:00Z", map[string][]byte{telegramPath(): telegramV2(t)})
	old := str(sub(env.state("telegram"), "installedVersion"), "contentSha256")
	beforeCommands := env.r.cmdCount
	revision := env.mustOK(env.get("/api/routes/catalog-schedule.cgi"))["revision"]
	saved := false
	client := g.srv.Client()
	real := client.Transport
	if real == nil {
		real = http.DefaultTransport
	}
	env.e.http = &http.Client{Transport: auditSettingsTransport(func(req *http.Request) (*http.Response, error) {
		if !saved && strings.Contains(req.URL.Path, "/branches/") {
			result := env.mustOK(env.callH("POST", "/api/routes/catalog-schedule.cgi",
				fmt.Sprintf(`{"autoApply":false,"expectedRevision":%q}`, revision), scheduleHeaders))
			saved = result["autoApply"] == false
			if !saved {
				t.Fatal("owner change was not confirmed")
			}
		}
		return real.RoundTrip(req)
	})}
	_, err := env.e.runCatalogUpdate(context.Background(), "SCHEDULER", nil)
	if err != nil || !saved {
		t.Fatalf("test did not reach persisted user preference, saved=%v, err=%v", saved, err)
	}
	after := str(sub(env.state("telegram"), "installedVersion"), "contentSha256")
	if after != old || env.r.cmdCount != beforeCommands {
		t.Fatalf("confirmed autoApply=false, but the live catalogue job still installed a new set (digest changed=%t, additional native commands=%d)", after != old, env.r.cmdCount-beforeCommands)
	}
}
