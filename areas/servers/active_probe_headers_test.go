package servers

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	probehealth "github.com/BROadmin/broray/modules/health"
	"github.com/BROadmin/broray/modules/xray"
)

func TestActiveHTTPSContinuesAfterRejectedHeaders(t *testing.T) {
	testHTTPSContinuesAfterRejectedHeaders(t, false)
}

func TestIsolatedHTTPSContinuesAfterRejectedHeaders(t *testing.T) {
	testHTTPSContinuesAfterRejectedHeaders(t, true)
}

func testHTTPSContinuesAfterRejectedHeaders(t *testing.T, isolated bool) {
	t.Helper()
	const child = "BRORAY_ACTIVE_PROBE_HEADERS_CHILD"
	if os.Getenv(child) != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1")
		output, err := cmd.CombinedOutput()
		t.Logf("fresh system trust fixture:\n%s", output)
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	certTemplate, _ := dpiProposalControl(t)
	var requests atomic.Int32
	control := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.Host {
		case "cp.cloudflare.com":
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "www.gstatic.com":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	control.TLS = certTemplate.TLS.Clone()
	control.StartTLS()
	t.Cleanup(control.Close)
	caFile := filepath.Join(t.TempDir(), "control.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: control.TLS.Certificates[0].Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", caFile)
	t.Setenv("SSL_CERT_DIR", t.TempDir())

	port := freeTCP(t)
	config, err := json.Marshal(map[string]any{
		"log":       map[string]any{"loglevel": "warning"},
		"inbounds":  []any{map[string]any{"listen": "127.0.0.1", "port": port, "protocol": "socks"}},
		"outbounds": []any{map[string]any{"protocol": "freedom", "settings": map[string]any{"redirect": control.Listener.Addr().String(), "finalRules": []any{map[string]any{"action": "allow", "ip": []any{"127.0.0.0/8"}}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if isolated {
		e := newEnv(t)
		bin := e.d.Root.XrayBinary()
		if err := os.Symlink(os.Getenv("BRORAY_XRAY_BIN"), bin); err != nil {
			t.Fatal(err)
		}
		e.s.xrayTest = func(ctx context.Context, path string) error { return xray.Test(ctx, bin, path) }
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		started := time.Now()
		result := e.s.isolatedProbe(ctx, nil, config)
		t.Logf("isolated probe elapsed %v, requests %d, stage %s", time.Since(started), requests.Load(), result.Stage)
		if !result.Success || ctx.Err() != nil || requests.Load() != 2 {
			t.Fatalf("503 headers blocked the healthy fallback: %+v", result)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "xray.json")
	startXray(t, os.Getenv("BRORAY_XRAY_BIN"), path, config, port, nil)
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	started := time.Now()
	result := e.s.socksProbe(ctx, path, "fixture")
	t.Logf("active probe elapsed %v, requests %d, controls %+v", time.Since(started), requests.Load(), result["controls"])
	controls, ok := result["controls"].([]probehealth.ControlObservation)
	if result["status"] != "healthy" || result["errorCode"] != "" || requests.Load() != 2 || !ok || len(controls) != 2 {
		t.Fatalf("503 headers blocked the healthy fallback: %+v", result)
	}
	if controls[0].Target != "cloudflare" || controls[0].HTTPStatus != 503 || controls[0].CurlCode != 0 ||
		controls[1].Target != "google" || controls[1].HTTPStatus != 204 || controls[1].CurlCode != 0 {
		t.Fatalf("unexpected first-response and fallback observations: %+v", controls)
	}
}
