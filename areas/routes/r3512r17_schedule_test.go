package routes

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type auditTransport func(*http.Request) (*http.Response, error)

func (fn auditTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type auditManifestBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b auditManifestBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func TestR17InterruptedCatalogAfterManifest(t *testing.T) {
	env, fixture := newPublicCatalogFixture(t)
	env.setSchedule(6, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := *env.e.http
	transport := client.Transport
	client.Transport = auditTransport(func(req *http.Request) (*http.Response, error) {
		resp, err := transport.RoundTrip(req)
		if err == nil && req.URL.Path == "/site/manifest.json" && resp.StatusCode == http.StatusOK {
			resp.Body = auditManifestBody{ReadCloser: resp.Body, cancel: cancel}
		}
		return resp, err
	})
	env.e.http = &client
	res, err := env.e.runCatalogUpdate(ctx, "SCHEDULER", nil)
	st := env.e.readScheduleStatus()
	fixture.mu.Lock()
	calls := fixture.requests["site/manifest.json"]
	fixture.mu.Unlock()
	if !errors.Is(ctx.Err(), context.Canceled) || calls != 1 || res["headCommit"] == nil {
		t.Fatal("cancellation did not occur after a valid manifest", calls, ctx.Err(), res["headCommit"])
	}
	if !errors.Is(err, context.Canceled) || res["result"] != "interrupted" || st["lastResult"] != "interrupted" || st["retryEpoch"] != nil || len(sub(st, "bundles")) != 0 || !strings.Contains(str(res, "message"), "0 из 70") {
		t.Fatalf("CATALOG_CANCEL_RESULT: result=%v persisted=%v processed=%d retry=%v err=%v",
			res["result"], st["lastResult"], len(sub(st, "bundles")), st["retryEpoch"], err)
	}
}

func TestR17LegacyCatalogBusyIsDeferred(t *testing.T) {
	env, g := schedEnv(t)
	env.installBundle("telegram")
	env.setSchedule(6, true)
	g.addCommit(commit2, "2026-11-01T10:00:00Z", map[string][]byte{telegramPath(): telegramV2(t)})
	release, ok := env.d.Lock.TryAcquire("operations", "servers:quality", "x")
	if !ok {
		t.Fatal("failed to acquire fixture operation fence")
	}
	defer release()
	res := env.runUpdate()
	st := env.e.readScheduleStatus()
	if !strings.Contains(str(res, "message"), "Отложено") || st["retryEpoch"] == nil {
		t.Fatal("fixture did not reach deferred state")
	}
	if st["lastResult"] != "deferred" {
		t.Fatalf("CATALOG_BUSY_RESULT: result=%v persisted=%v retryScheduled=%t message=%v",
			res["result"], st["lastResult"], st["retryEpoch"] != nil, res["message"])
	}
}

// The transport sets a deadline cause exactly after reading the updated BAT,
// so the partial-scan check does not depend on host CPU or timer scheduling.
type catalogDeadline struct{ context.Context }

func (c catalogDeadline) Err() error { return context.Cause(c.Context) }

func TestR17CatalogDeadlineAfterPartialScan(t *testing.T) {
	const id = "telegram"
	for _, mode := range []string{"enabled", "paused", "off"} {
		t.Run(mode, func(t *testing.T) {
			env, fixture := newPublicCatalogFixture(t)
			installed := sub(env.installBundle(id), "installedVersion")
			env.mustOK(env.post("/api/routes/check.cgi?bundleId=" + id))
			env.setSchedule(6, false)
			if mode == "paused" {
				if err := env.d.Queue.SetPaused(true); err != nil {
					t.Fatal(err)
				}
			} else if mode == "off" {
				env.setSchedule(0, false)
			}
			fixture.update(t, env.e, id)
			bat := env.e.publicListing().service(id).Files.BAT.Path
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			client := *env.e.http
			transport := client.Transport
			client.Transport = auditTransport(func(req *http.Request) (*http.Response, error) {
				resp, err := transport.RoundTrip(req)
				if err == nil && req.URL.Path == "/mirror/"+bat && resp.StatusCode == http.StatusOK {
					resp.Body = auditManifestBody{ReadCloser: resp.Body, cancel: func() { cancel(context.DeadlineExceeded) }}
				}
				return resp, err
			})
			env.e.http = &client
			res, err := env.e.runCatalogUpdate(catalogDeadline{ctx}, "SCHEDULER", nil)
			st := env.e.readScheduleStatus()
			processed := len(sub(st, "bundles"))
			if !errors.Is(err, context.DeadlineExceeded) || res["result"] != "interrupted" ||
				processed <= 0 || processed >= len(builtins) || !sameJSON(installed, sub(env.state(id), "installedVersion")) {
				t.Fatalf("partial run: status=%v processed=%d err=%v", res["result"], processed, err)
			}
			retry, gotRetry := intOf(st["retryEpoch"])
			if gotRetry != (mode == "enabled") || gotRetry && time.Until(time.Unix(int64(retry), 0)) > catalogRetry {
				t.Fatalf("unexpected retry for %s: %v", mode, st["retryEpoch"])
			}
		})
	}
}

func TestR17PublishedCatalogBusyIsDeferred(t *testing.T) {
	const id = "telegram"
	env, fixture := newPublicCatalogFixture(t)
	env.installBundle(id)
	env.mustOK(env.post("/api/routes/check.cgi?bundleId=" + id))
	env.setSchedule(6, true)
	fixture.update(t, env.e, id)
	release, ok := env.d.Lock.TryAcquire("operations", "servers:quality", "x")
	if !ok {
		t.Fatal("failed to acquire fixture operation fence")
	}
	defer release()
	res, err := env.e.runCatalogUpdate(context.Background(), "SCHEDULER", nil)
	st := env.e.readScheduleStatus()
	if err != nil || sub(sub(st, "bundles"), id)["result"] != "busy" || st["retryEpoch"] == nil {
		t.Fatal("current catalog did not reach expected deferred state", res, err)
	}
	if st["lastResult"] != "deferred" || !strings.Contains(str(res, "message"), "Отложено") || env.e.scheduleView()["nextCheckAt"] == nil {
		t.Fatalf("PUBLISHED_CATALOG_BUSY_RESULT: status=%v retryScheduled=%t message=%v err=%v",
			st["lastResult"], st["retryEpoch"] != nil, res["message"], err)
	}
}
