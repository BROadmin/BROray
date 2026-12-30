package servers

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/xraywire"
)

func drive3516() map[string]any {
	o := nativeTestOutbound("xdrive")
	group := o["settings"].(map[string]any)["vnext"].([]any)[0].(map[string]any)
	user := group["users"].([]any)[0].(map[string]any)
	o["settings"] = map[string]any{"address": group["address"], "port": group["port"], "id": user["id"], "encryption": user["encryption"], "level": 8, "multiplex": map[string]any{"maxInnerConns": 128}}
	o["mux"] = map[string]any{"enabled": true, "concurrency": 128}
	return o
}

func TestMultiplex3516Formats(t *testing.T) {
	for _, mode := range []string{"both", "modern", "legacy", "udp", "defaults"} {
		t.Run(mode, func(t *testing.T) {
			o := drive3516()
			modern := get(o, "settings", "multiplex").(map[string]any)
			switch mode {
			case "modern":
				delete(o, "mux")
			case "legacy":
				delete(o["settings"].(map[string]any), "multiplex")
			case "udp":
				delete(o, "mux")
				modern["xudpMaxInnerConns"] = 4
				modern["xudpProxyUDP443"] = "allow"
				modern["maxReuseTimes"] = 1024
			case "defaults":
				o["mux"] = map[string]any{"enabled": true}
				modern["maxInnerConns"] = 8
			}
			r := parseNativeFixture(t, o)
			if r["network"] != "xdrive" || has(r, "importProfile") || get(r, "mux", "enabled") != true {
				t.Fatal("supported XDrive still blocked")
			}
			out, err := Outbound(r)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(map[string]any{"outbounds": []any{out}})
			wire, err := xraywire.Project(b)
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct{ Outbounds []map[string]any }
			if json.Unmarshal(wire, &cfg) != nil || len(cfg.Outbounds) != 1 {
				t.Fatal("bad wire")
			}
			got := cfg.Outbounds[0]
			if has(got, "mux") || !jsonEq(get(got, "settings", "multiplex", "maxInnerConns"), modern["maxInnerConns"]) {
				t.Fatal("wrong wire limit")
			}
			if mode == "udp" && (!jsonEq(get(got, "settings", "multiplex", "xudpMaxInnerConns"), 4) || get(got, "settings", "multiplex", "xudpProxyUDP443") != "allow") {
				t.Fatal("UDP lost")
			}
			if mode == "both" {
				if bin := os.Getenv("BRORAY_XRAY_BIN"); bin != "" {
					cmd := exec.Command(bin, "run", "-test", "-config", "stdin:")
					cmd.Stdin = bytes.NewReader(wire)
					if err := cmd.Run(); err != nil {
						t.Fatal("Xray rejected synthetic wire", err)
					}
				}
			}
		})
	}
}

func TestMultiplex3516Guards(t *testing.T) {
	for _, name := range []string{"conflict", "disabled", "udp", "reuse", "extra", "unknown", "null", "fraction", "negative", "overflow", "string", "policy", "empty"} {
		t.Run(name, func(t *testing.T) {
			o := drive3516()
			m := get(o, "settings", "multiplex").(map[string]any)
			switch name {
			case "conflict":
				m["maxInnerConns"] = 64
			case "disabled":
				o["mux"].(map[string]any)["enabled"] = false
			case "udp":
				m["xudpMaxInnerConns"] = 5
			case "reuse":
				m["maxReuseTimes"] = 11
			case "extra":
				m["future"] = 1
			case "unknown":
				o["future"] = true
			case "null":
				m["xudpMaxInnerConns"] = nil
			case "fraction":
				m["maxInnerConns"] = 1.5
			case "negative":
				m["maxInnerConns"] = -1
			case "overflow":
				m["maxInnerConns"] = 32768
			case "string":
				m["maxInnerConns"] = "128"
			case "policy":
				m["xudpProxyUDP443"] = "other"
			case "empty":
				delete(o, "mux")
				delete(m, "maxInnerConns")
			}
			b, _ := json.Marshal(o)
			r, err := ParseLink(string(b), "blocked", nil)
			if err != nil {
				return
			}
			if !has(r, "importProfile") {
				t.Fatal("unsafe promotion")
			}
			if _, err := Outbound(r); err == nil {
				t.Fatal("unsafe execution")
			}
		})
	}
}

func TestMultiplex3516Stored(t *testing.T) {
	o := drive3516()
	proj := normalize(o)
	delete(proj["settings"].(map[string]any), "multiplex")
	r := parseNativeFixture(t, proj)
	r["name"] = "Saved"
	r["source"] = map[string]any{"type": "subscription", "subscriptionId": "demo", "nodeIndex": 1}
	old, err := WrapUnavailableXray(r, normalize(o))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	if err = WriteRecord(e.d, old); err != nil {
		t.Fatal(err)
	}
	path := RecordPath(e.d, "native-test")
	before, _ := os.ReadFile(path)
	got, err := ReadRecord(e.d, "native-test")
	if err != nil || got["network"] != "xdrive" || got["name"] != "Saved" || !jsonValueEqual(got["source"], old["source"]) || got["id"] != old["id"] {
		t.Fatal("saved record not recovered")
	}
	if b, _ := Marshal(MaskRecord(got)); strings.Contains(string(b), "synthetic-private") {
		t.Fatal("secret exposure")
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, before) {
		t.Fatal("read changed file")
	}
	for _, key := range []string{"address", "sourceCommit", "conflict", "extra"} {
		bad := normalize(old)
		switch key {
		case "address":
			bad["address"] = "mismatch.test"
		case "sourceCommit":
			bad["importProfile"].(map[string]any)["sourceCommit"] = "wrong"
		case "conflict":
			get(bad, "importProfile", "node", "settings", "multiplex").(map[string]any)["maxInnerConns"] = 99
		case "extra":
			get(bad, "importProfile", "node").(map[string]any)["unknown"] = 1
		}
		b, _ := Marshal(bad)
		if os.WriteFile(path, b, 0600) != nil {
			t.Fatal("fixture")
		}
		if got, err := ReadRecord(e.d, "native-test"); err == nil && !has(got, "importProfile") {
			t.Fatal("invalid record recovered", key)
		}
	}
}

func TestMultiplex3516PublicViews(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.d.Root.XrayBinary(), []byte("#!/bin/sh\necho 'Xray 26.12.22 (test)'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	o := drive3516()
	delete(o, "mux")
	projection := normalize(o)
	delete(projection["settings"].(map[string]any), "multiplex")
	r := parseNativeFixture(t, projection)
	old, err := WrapUnavailableXray(r, normalize(o))
	if err != nil {
		t.Fatal(err)
	}
	if err = WriteRecord(e.d, old); err != nil {
		t.Fatal(err)
	}
	summary, err := e.s.summary(e.d.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	details, err := e.s.details("native-test")
	if err != nil {
		t.Fatal(err)
	}
	rows, ok := summary["servers"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatal("missing row")
	}
	for _, row := range []map[string]any{rows[0].(map[string]any), details} {
		b, _ := json.Marshal(row)
		if get(row, "connectionSupport", "supported") != true || row["active"] != false || bytes.Contains(b, []byte("synthetic-private")) || bytes.Contains(b, []byte(importedProfileUnavailable)) {
			t.Fatal("incorrect public recovery view")
		}
	}
	b, _ := Marshal(old)
	duplicate := append([]byte(`{"network":"unavailable",`), bytes.TrimSpace(b)[1:]...)
	if got, ok := DecodeStoredRecord(duplicate); ok && got["network"] != "unavailable" {
		t.Fatal("ambiguous JSON promoted")
	}
}

func TestMultiplex3516Zero(t *testing.T) {
	for _, modern := range []map[string]any{
		{"maxInnerConns": 0, "xudpMaxInnerConns": 1},
		{"maxInnerConns": 12, "xudpMaxReuseTimes": 2},
		{"maxInnerConns": 12, "xudpMaxInnerConns": 0, "xudpProxyUDP443": []any{}},
	} {
		o := drive3516()
		delete(o, "mux")
		o["settings"].(map[string]any)["multiplex"] = modern
		b, _ := json.Marshal(o)
		r, err := ParseLink(string(b), "nonrepresentable", nil)
		if err == nil && (!has(r, "importProfile") || r["network"] != "unavailable") {
			t.Fatal("lost modern setting")
		}
	}
}

func TestMultiplex3516Warnings(t *testing.T) {
	o := drive3516()
	delete(o, "mux")
	projection := normalize(o)
	delete(projection["settings"].(map[string]any), "multiplex")
	r := parseNativeFixture(t, projection)
	addNativeImportWarning(r, "preserve-me")
	old, err := WrapUnavailableXray(r, normalize(o))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Marshal(old)
	if !bytes.Contains(b, []byte("mux.enabled=true")) {
		t.Fatal("missing legacy fixture warning")
	}
	fresh, ok := DecodeStoredRecord(b)
	if !ok || fresh["network"] != "xdrive" {
		t.Fatal("not recovered")
	}
	b, _ = Marshal(fresh)
	if bytes.Contains(b, []byte("mux.enabled=true")) || !bytes.Contains(b, []byte("preserve-me")) {
		t.Fatal("obsolete or missing warning")
	}
}
