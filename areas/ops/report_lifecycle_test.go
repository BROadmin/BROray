package ops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/xray"
)

func TestReportXrayLifecycleAfterReopen(t *testing.T) {
	a := testArea(t)
	a.d.App = app.New(a.d.Root, platform.DefaultConfig(), a.d.Log)
	p := a.d.App.Xray
	ctx := context.Background()
	t.Cleanup(func() { _ = p.Stop(ctx) })
	waitFor := func(check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			if check() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("Xray lifecycle record was not confirmed")
	}
	p.RecordBootDecision("skipped", "no_active_server")
	p.Binary = "/bin/sh"
	p.Args = []string{"-c", "exit 37", "private-fixture"}
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(func() bool { return p.RuntimeSnapshot().ExitConfirmed })
	if err := p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	p.Args = []string{"-c", "exec sleep 30"}
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.StopFor(ctx, xray.StopDeactivate); err != nil {
		t.Fatal(err)
	}
	if stop := p.LifecycleReport().LastStop; stop == nil || stop.Source != "server_deactivation" {
		t.Fatal("successful stop returned before the stop receipt was visible")
	}
	op := a.d.Queue.StartOperation("", "dns_operation", "dns:check", "SYSTEM", "cooperative", "")
	for range 510 {
		a.d.Queue.Journal().Append(op, "phase", "", "")
	}
	op.Finish(nil)

	// Reopen both the report coordinator and the process owner on the same disk.
	// A new boot decision can coexist with a previous owner's exit and stop.
	a.d.Queue = compat.NewCoordinator(a.d)
	a.d.App.Xray = xray.NewProcess(a.d.Root)
	a.d.App.Xray.RecordBootDecision("skipped", "no_active_server")
	rep := call(t, "GET", "/api/operations/report.cgi", "", nil)
	if rep.Code != 200 || strings.Contains(rep.Raw, "private-fixture") {
		t.Fatalf("report status=%d, private data=%t", rep.Code, strings.Contains(rep.Raw, "private-fixture"))
	}
	if rep.Body["journal"].(map[string]any)["truncated"] != true || len(rep.Body["events"].([]any)) != 500 {
		t.Fatal("background events did not exhaust the journal tail")
	}
	st := rep.Body["runtimeDetails"].(map[string]any)["xray"].(map[string]any)
	events := st["lifecycle"].(map[string]any)
	boot := events["boot"].(map[string]any)
	launch := events["lastLaunch"].(map[string]any)
	exit := events["lastUnexpectedExit"].(map[string]any)
	stop := events["lastStop"].(map[string]any)
	if st["state"] != "stopped" || st["wanted"] != false || events["storage"] != "saved" ||
		boot["result"] != "skipped" || boot["reason"] != "no_active_server" ||
		launch["result"] != "spawned" || launch["phase"] != "spawn" ||
		exit["result"] != "exited" || exit["exitCode"] != float64(37) ||
		stop["source"] != "server_deactivation" || stop["result"] != "stopped" ||
		exit["daemonStartedAt"] == boot["daemonStartedAt"] {
		t.Fatalf("unexpected report state %v, lifecycle %v", st["state"], events)
	}
}

func TestReportXrayLaunchFailureAndStorage(t *testing.T) {
	a := testArea(t)
	a.d.App = app.New(a.d.Root, platform.DefaultConfig(), a.d.Log)
	p := a.d.App.Xray
	p.Binary, p.Args = a.d.Path("private-fixture"), []string{"unused"}
	if err := p.Start(a.d.Ctx); err == nil {
		t.Fatal("missing binary was accepted")
	}
	rep := call(t, "GET", "/api/operations/report.cgi", "", nil)
	events := rep.Body["runtimeDetails"].(map[string]any)["xray"].(map[string]any)["lifecycle"].(map[string]any)
	launch := events["lastLaunch"].(map[string]any)
	if rep.Code != 200 || launch["result"] != "failed" || launch["phase"] != "binary" || strings.Contains(rep.Raw, "private-fixture") {
		t.Fatalf("report status=%d, launch=%v", rep.Code, launch)
	}
	path := filepath.Join(a.d.Root.State(), "xray-lifecycle.json")
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"boot":{"source":"private-fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.d.App.Xray = xray.NewProcess(a.d.Root)
	if report := a.d.App.Xray.LifecycleReport(); report.Storage != "read_failed" || report.Boot != nil {
		t.Fatalf("untrusted receipt reached report: %+v", report)
	}
}
