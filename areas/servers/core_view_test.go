package servers

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCoreCapabilityPublicView(t *testing.T) {
	for _, version := range []string{"26.10.31", "26.11.9"} {
		t.Run(version, func(t *testing.T) {
			e := newEnv(t)
			if err := os.WriteFile(e.d.Root.XrayBinary(), []byte("#!/bin/sh\necho 'Xray "+version+" (test)'\n"), 0755); err != nil {
				t.Fatal(err)
			}
			r := parseNativeFixture(t, nativeTestOutbound("xdrive"))
			if err := WriteRecord(e.d, r); err != nil {
				t.Fatal(err)
			}
			summary, err := e.s.summary(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			details, err := e.s.details("native-test")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(nativeTestOutbound("xdrive"))
			preview, err := e.s.preview(string(raw), "")
			if err != nil {
				t.Fatal(err)
			}
			view := []map[string]any{details, preview}
			rows, ok := summary["servers"].([]any)
			if !ok {
				t.Fatal("summary has no servers")
			}
			view = append(view, rows[0].(map[string]any))
			for _, row := range view {
				support, _ := row["connectionSupport"].(map[string]any)
				if support["minimumCore"] != "26.11.9" {
					t.Error("minimum core missing")
				}
				if support["supported"] != (version == "26.11.9") {
					t.Error("public support disagrees with runtime")
				}
				b, _ := json.Marshal(row)
				if strings.Contains(string(b), "synthetic-private") {
					t.Error("private data in view")
				}
			}
		})
	}
}

func TestBalancedManualPreviewReportsCoreSupport(t *testing.T) {
	for _, trial := range []struct {
		name, version string
		supported     bool
	}{
		{name: "older", version: "26.10.31"},
		{name: "tested", version: "26.11.9", supported: true},
		{name: "newer", version: "26.12.1"},
		{name: "unknown"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			env := newEnv(t)
			versionOutput := "#!/bin/sh\nexit 0\n"
			if trial.version != "" {
				versionOutput = "#!/bin/sh\necho 'Xray " + trial.version + " (test)'\n"
			}
			if err := os.WriteFile(env.d.Root.XrayBinary(), []byte(versionOutput), 0755); err != nil {
				t.Fatal(err)
			}
			request := func(fields map[string]any) map[string]any {
				t.Helper()
				fields["uri"] = dualObserverSource
				fields["observer"] = "observatory"
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				response := call(t, "POST", "/api/servers/import.cgi", string(body), nil)
				if response.Code != 200 {
					t.Fatalf("import endpoint returned %d: %s", response.Code, response.Raw)
				}
				return response.Body["data"].(map[string]any)
			}
			var canonical any
			for _, mode := range []string{"", manualProfileMode} {
				fields := map[string]any{"preview": true}
				if mode != "" {
					fields["importMode"], fields["importItem"] = mode, 1
				}
				view := request(fields)
				if get(view, "xrayProfile", "observer") != "observatory" {
					t.Fatal("the selected managed profile is missing")
				}
				if actual := get(view, "connectionSupport", "supported"); actual != trial.supported {
					t.Errorf("preview mode %q reports support %v, want %v", mode, actual, trial.supported)
				}
				if !trial.supported && (get(view, "connectionSupport", "code") != "XRAY_PROFILE_CORE_UNVERIFIED" ||
					!strings.Contains(asString(get(view, "connectionSupport", "message")), "26.11.9")) {
					t.Errorf("preview mode %q does not report the required core", mode)
				}
				canonical = view["canonical"]
			}
			if ids, err := RecordIDs(env.d); err != nil || len(ids) != 0 || len(env.applied) != 0 {
				t.Fatal("preview requests changed records or Xray")
			}
			saved := request(map[string]any{"importMode": manualProfileMode, "importItem": 1, "importCanonical": canonical})
			if saved["imported"] != true || len(env.applied) != 0 {
				t.Fatal("saving the profile must succeed without applying it")
			}
		})
	}
}
