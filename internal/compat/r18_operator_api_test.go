package compat

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
)

func TestR18OperatorAPIRequiresExactConfirmationAndOrigin(t *testing.T) {
	d := testDeps(t)
	calls := 0
	d.OperatorRecovery = &OperatorRecoveryHooks{Plan: func() (map[string]any, error) { return map[string]any{"planHash": SHA256Hex([]byte("plan"))}, nil }, Start: func(nonce, plan string) (map[string]any, error) {
		calls++
		return map[string]any{"nonce": nonce, "phase": "admitted"}, nil
	}, Status: func(nonce string) (map[string]any, error) {
		return map[string]any{"nonce": nonce, "phase": "confirmed"}, nil
	}}
	InstallOperatorRecoveryAPI(d)
	plan, nonce := SHA256Hex([]byte("plan")), RandHex(16)
	body := `{"nonce":"` + nonce + `","planHash":"` + plan + `","confirmInterruption":true}`
	call := func(method, path, payload, origin string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(payload))
		request.Header.Set("Origin", origin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-BROray-Request", "operations")
		response := httptest.NewRecorder()
		if !cgi.Serve(response, request, request.URL.Path, nil) {
			t.Fatal("route missing", path)
		}
		return response
	}
	for _, candidate := range []string{
		strings.Replace(body, `true`, `false`, 1),
		strings.Replace(body, `"confirmInterruption":true`, `"other":true`, 1),
		strings.TrimSuffix(body, "}") + `,"extra":true}`,
		strings.TrimSuffix(body, "}") + `,"nonce":"` + nonce + `"}`,
		strings.TrimSuffix(body, "}") + `,"planHash":"` + plan + `"}`,
		strings.TrimSuffix(body, "}") + `,"confirmInterruption":false}`,
		strings.TrimSuffix(body, "}") + `,"confirmInterruption":true}`,
		strings.TrimSuffix(body, "}") + `,"n\u006fnce":"` + nonce + `"}`,
	} {
		if response := call("POST", "/api/operations/recovery-start.cgi", candidate, "http://example.com"); response.Code != 400 || calls != 0 {
			t.Fatal("invalid confirmation admitted", response.Code, response.Body.String(), calls)
		}
	}
	if response := call("POST", "/api/operations/recovery-start.cgi", body, "https://foreign.example"); response.Code != 403 || calls != 0 {
		t.Fatal("foreign origin admitted", response.Code, calls)
	}
	if response := call("POST", "/api/operations/recovery-start.cgi", body, "http://example.com"); response.Code != 202 || calls != 1 {
		t.Fatal("valid continuation rejected", response.Code, response.Body.String())
	}
	if len(d.Queue.live) != 0 {
		t.Fatal("HTTP recovery entered normal queue")
	}
	for _, candidate := range []string{
		`{"nonce":"` + nonce + `","nonce":"` + nonce + `"}`,
		`{"nonce":"` + RandHex(16) + `","nonce":"` + nonce + `"}`,
		`{"nonce":"` + nonce + `","n\u006fnce":"` + nonce + `"}`,
	} {
		if response := call("POST", "/api/operations/recovery-status.cgi", candidate, "http://example.com"); response.Code != 400 {
			t.Fatal("ambiguous status lookup accepted", response.Code)
		}
	}
	if response := call("POST", "/api/operations/recovery-status.cgi", `{"nonce":"`+nonce+`"}`, "http://example.com"); response.Code != 200 {
		t.Fatal("status lookup", response.Code, response.Body.String())
	}
}

func TestR18ProtectedReceiptInspectionCreatesNoJournal(t *testing.T) {
	root := platform.Root{Dir: t.TempDir()}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := queuereceipts.InitializeFresh(root); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadProtectedRequestReceipt(root, RandHex(16)); err != nil || found {
		t.Fatal("fresh read", found, err)
	}
	if _, err := os.Lstat(filepath.Join(root.Data(), "state")); !os.IsNotExist(err) {
		t.Fatal("receipt status initialized coordinator journal", err)
	}
}
