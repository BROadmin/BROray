package routes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
)

const rollbackAPI = "/api/routes/recover-rollback.cgi"

func pendingDelete(t *testing.T) (*testEnv, string, string) {
	t.Helper()
	env := newEnv(t)
	preview := env.mustOK(env.call("POST", "/api/routes/custom-preview.cgi", previewBody("Recovery", [2]string{"routes.bat", "route add 198.51.100.20 mask 255.255.255.255 0.0.0.0"})))
	row := env.mustOK(env.call("POST", "/api/routes/custom-commit.cgi", map[string]any{"token": preview["token"], "name": "Recovery"}))
	id := row["bundleId"].(string)
	env.exportBundle(id)
	before := strings.Join(env.r.running(), "\n")
	token := env.preflightToken(id, "delete")
	env.r.failCmd = func(cmd string, _ int) bool {
		return cmd == "system configuration save" || strings.HasPrefix(cmd, "ip route ")
	}
	env.wantErr(env.post("/api/routes/delete.cgi?bundleId="+id+"&preflightToken="+token), 502, "ROUTES_DELETE_FAILED")
	if env.r.routeCount("Proxy0") != 0 || !fileExists(env.e.rollbackMarker()) {
		t.Fatal("fixture did not leave partially applied delete and rollback marker")
	}
	status := env.mustOK(env.get("/api/routes/operation-status.cgi"))
	if status["pending"] != true || status["resumable"] != false || status["rollbackRequired"] != true {
		t.Fatalf("fixture did not leave a nonresumable route lock: %v", status)
	}
	env.r.failCmd = nil
	return env, id, before
}

func assertRecovered(t *testing.T, env *testEnv, before string) {
	t.Helper()
	if env.e.rollbackBlocked() || env.d.Lock.Busy() {
		t.Fatal("recovery left routes blocked")
	}
	if running, startup := strings.Join(env.r.running(), "\n"), strings.Join(env.r.startup, "\n"); running != before || startup != before {
		t.Fatal("working or saved routes were not restored to their original state")
	}
}

func TestWebUIRecoverUnconfirmedCustomDelete(t *testing.T) {
	env, _, before := pendingDelete(t)
	env.wantErr(env.post("/api/routes/check.cgi?bundleId=telegram"), 409, "ROUTES_OPERATION_BUSY")
	env.mustOK(env.post(rollbackAPI))
	assertRecovered(t, env, before)
	env.mustOK(env.post("/api/routes/check.cgi?bundleId=telegram"))
	env.wantErr(env.post(rollbackAPI), 409, "ROUTES_ROLLBACK_NOT_PENDING")
}

func TestWebUIRecoveryRejectsUnrelatedConfiguration(t *testing.T) {
	for _, drift := range []string{"running", "startup", "attributes"} {
		t.Run(drift, func(t *testing.T) {
			env, _, before := pendingDelete(t)
			saved := append([]string(nil), env.r.startup...)
			switch drift {
			case "running":
				env.r.header = append(env.r.header, "interface Test0")
			case "startup":
				env.r.startup = append(env.r.startup, "ip route 192.0.2.0 255.255.255.0 Wireguard7 auto")
			case "attributes":
				env.r.routes = append(env.r.routes, "ip route 198.51.100.20 Proxy0 1300")
			}
			count := len(env.r.commands)
			env.wantErr(env.post(rollbackAPI), 409, "ROUTES_ROLLBACK_UNCONFIRMED")
			if len(env.r.commands) != count || !env.d.Lock.Busy() || !fileExists(env.e.rollbackMarker()) {
				t.Fatal("recovery issued commands or cleared protection on external configuration drift")
			}
			switch drift {
			case "running":
				env.r.header = env.r.header[:len(env.r.header)-1]
			case "startup":
				env.r.startup = saved
			case "attributes":
				env.r.routes = nil
			}
			env.mustOK(env.post(rollbackAPI))
			assertRecovered(t, env, before)
		})
	}
}

func TestWebUIRecoverySurvivesDaemonRestartAndExcludesOtherRequests(t *testing.T) {
	env, _, before := pendingDelete(t)
	candidates, err := env.e.routeTransactions("", false)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("recovery fixture has no unique journal: %v", err)
	}
	h, _ := env.d.Lock.Current()
	finish, ok := env.d.Lock.BeginRouteRollback(h, candidates[0].name)
	if !ok {
		t.Fatal("could not reserve fixture recovery")
	}
	env.wantErr(env.post(rollbackAPI), 409, "ROUTES_OPERATION_BUSY")
	if env.d.Lock.ClearPending() {
		t.Fatal("generic clear stole active recovery")
	}
	// Re-open even though the old process has never finished its in-memory reservation.
	lock := compat.NewGlobalLock(env.d.RunPath("global-operation.json"))
	env.d.Lock, env.e.lock = lock, lock
	env.mustOK(env.post(rollbackAPI))
	assertRecovered(t, env, before)
	if !finish(false) {
		t.Fatal("old simulated process did not hold its own in-memory reservation")
	}
}

func TestWebUILegacyDeleteRecoveryUsesStartupWithoutSaving(t *testing.T) {
	for _, retained := range []bool{true, false} {
		name := "startup_has_original"
		if !retained {
			name = "startup_does_not_prove_origin"
		}
		t.Run(name, func(t *testing.T) {
			env, id, before := pendingDelete(t)
			candidates, err := env.e.routeTransactions("", false)
			if err != nil || len(candidates) != 1 {
				t.Fatal("no original delete journal")
			}
			tx := candidates[0]
			// Recreate the exact flat format used by public 3.5.12. The
			// release never stored inverse commands or original local bytes here.
			flat := env.e.p("transactions", "delete-"+id+"-20261209-224109.json")
			if err := os.Rename(tx.path, flat); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(filepath.Dir(tx.path), "recovery.json")); err != nil {
				t.Fatal(err)
			}
			// An empty transaction directory is legitimate before its first record.
			original := filepath.Join(filepath.Dir(tx.path), "original")
			entries, err := os.ReadDir(original)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range entries {
				if err := os.Remove(filepath.Join(original, item.Name())); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(original); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Dir(tx.path)); err != nil {
				t.Fatal(err)
			}
			marker, _ := readObj(env.e.rollbackMarker())
			marker["work"] = flat
			if err := writeObj(env.e.rollbackMarker(), marker); err != nil {
				t.Fatal(err)
			}
			if !retained {
				env.r.startup = env.r.running()
			}
			saves, cmds := env.r.saveCount, len(env.r.commands)
			if retained {
				env.mustOK(env.post(rollbackAPI))
				assertRecovered(t, env, before)
				if env.r.saveCount != saves {
					t.Fatal("legacy recovery saved configuration")
				}
			} else {
				env.wantErr(env.post(rollbackAPI), 409, "ROUTES_ROLLBACK_UNCONFIRMED")
				if len(env.r.commands) != cmds || !env.d.Lock.Busy() {
					t.Fatal("uncertain legacy recovery modified or unblocked router")
				}
			}
		})
	}
}

func TestWebUIRecoveryFinishesWhenRollbackWasAlreadyVerified(t *testing.T) {
	env, _, before := pendingDelete(t)
	candidates, err := env.e.routeTransactions("", false)
	if err != nil || len(candidates) != 1 {
		t.Fatal("no original delete journal")
	}
	tx := candidates[0]
	h, _ := env.d.Lock.Current()
	finish, ok := env.d.Lock.BeginRouteRollback(h, tx.name)
	if !ok {
		t.Fatal("could not reserve fixture recovery")
	}
	if err := env.e.recoverRollback(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if !finish(false) {
		t.Fatal("did not simulate failure before releasing the fence")
	}
	count := len(env.r.commands)
	env.mustOK(env.post(rollbackAPI))
	assertRecovered(t, env, before)
	if len(env.r.commands) != count {
		t.Fatal("already verified rollback sent additional commands")
	}
}

func TestRouteInstallDoesNotSaveUnrelatedKeeneticDraft(t *testing.T) {
	env := newEnv(t)
	env.mustOK(env.post("/api/routes/check.cgi?bundleId=telegram"))
	env.mustOK(env.post("/api/routes/download.cgi?bundleId=telegram"))
	token := env.preflightToken("telegram", "export")
	env.r.header = append(env.r.header, "interface Test0", "    description Independent draft", "!")
	startup := strings.Join(env.r.startup, "\n")
	count := len(env.r.commands)
	env.wantErr(env.post("/api/routes/export.cgi?bundleId=telegram&preflightToken="+token), 502, "ROUTES_EXPORT_FAILED")
	if len(env.r.commands) != count || strings.Join(env.r.startup, "\n") != startup || env.d.Lock.Busy() {
		t.Fatal("BROray changed Keenetic or left a recovery fence for an unapplied transaction")
	}
}

func TestScheduledBATRollbackHasSameWebUIRecovery(t *testing.T) {
	env := newEnv(t)
	env.mustOK(env.post("/api/routes/check.cgi?bundleId=telegram"))
	env.mustOK(env.post("/api/routes/download.cgi?bundleId=telegram"))
	before := strings.Join(env.r.running(), "\n")
	count := 0
	env.r.failCmd = func(cmd string, _ int) bool {
		if strings.HasPrefix(cmd, "ip route ") {
			count++
			return count == 20
		}
		return strings.HasPrefix(cmd, "no ip route ")
	}
	if err := env.e.withFence("export:scheduled", "telegram", func() error { return env.e.autoExport("telegram") }); err == nil {
		t.Fatal("scheduled apply unexpectedly succeeded")
	}
	status := env.mustOK(env.get("/api/routes/operation-status.cgi"))
	if status["rollbackRequired"] != true || !env.d.Lock.Busy() {
		t.Fatalf("scheduled incomplete rollback did not retain the WebUI recovery state: %v", status)
	}
	env.r.failCmd = nil
	env.mustOK(env.post(rollbackAPI))
	assertRecovered(t, env, before)
}

func TestRouteInstallDoesNotSaveDraftIntroducedDuringApply(t *testing.T) {
	env := newEnv(t)
	env.mustOK(env.post("/api/routes/check.cgi?bundleId=telegram"))
	env.mustOK(env.post("/api/routes/download.cgi?bundleId=telegram"))
	token := env.preflightToken("telegram", "export")
	before := strings.Join(env.r.running(), "\n")
	dirty := false
	env.r.failCmd = func(cmd string, _ int) bool {
		if !dirty && strings.HasPrefix(cmd, "ip route ") {
			env.r.header = append(env.r.header, "interface Test0", "    description Independent draft", "!")
			dirty = true
		}
		return false
	}
	env.wantErr(env.post("/api/routes/export.cgi?bundleId=telegram&preflightToken="+token), 502, "ROUTES_EXPORT_FAILED")
	if env.r.saveCount != 0 || !env.d.Lock.Busy() || strings.Join(env.r.startup, "\n") != before {
		t.Fatal("BROray saved a concurrent Keenetic draft or removed its protection")
	}
	env.r.header = env.r.header[:len(env.r.header)-3]
	env.r.failCmd = nil
	env.mustOK(env.post(rollbackAPI))
	assertRecovered(t, env, before)
}

func TestWebUIRecoverInterruptedStartupBackedRepair(t *testing.T) {
	env := newEnv(t)
	env.mustOK(env.post("/api/routes/check.cgi?bundleId=telegram"))
	env.mustOK(env.post("/api/routes/download.cgi?bundleId=telegram"))
	env.exportBundle("telegram")
	saved := strings.Join(env.r.startup, "\n")
	env.r.routes = env.r.routes[2:]
	before := strings.Join(env.r.running(), "\n")
	token := env.preflightToken("telegram", "export")
	adds := 0
	env.r.failCmd = func(cmd string, _ int) bool {
		if strings.HasPrefix(cmd, "ip route ") {
			adds++
			return adds == 2
		}
		return strings.HasPrefix(cmd, "no ip route ")
	}
	env.wantErr(env.post("/api/routes/export.cgi?bundleId=telegram&preflightToken="+token), 502, "ROUTES_EXPORT_FAILED")
	env.r.failCmd = nil
	saves := env.r.saveCount
	env.mustOK(env.post(rollbackAPI))
	if env.e.rollbackBlocked() || env.d.Lock.Busy() || env.r.saveCount != saves ||
		parseRunningConfig(env.r.running()).routeStateKey() != parseRunningConfig(strings.Split(before, "\n")).routeStateKey() || strings.Join(env.r.startup, "\n") != saved {
		t.Fatal("rollback did not restore the two distinct pre-operation states")
	}
	env.exportBundle("telegram")
	if env.r.saveCount != saves || strings.Join(env.r.startup, "\n") != saved {
		t.Fatal("retry unexpectedly saved working configuration")
	}
}
