package routes

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
)

func faviconPNG(t *testing.T, width int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, width, 16))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

type faviconRoundTrip func(*http.Request) (*http.Response, error)

func (fn faviconRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestCustomFaviconDownload(t *testing.T) {
	icon := faviconPNG(t, 16)
	for _, test := range []struct {
		name, redirect string
		body           []byte
		ok             bool
	}{
		{name: "raster under opaque content type", body: icon, ok: true},
		{name: "same HTTPS origin", redirect: "/assets/icon.png", body: icon, ok: true},
		{name: "other host", redirect: "https://other.example/icon.png", body: icon},
		{name: "HTTPS downgrade", redirect: "http://example.com/icon.png", body: icon},
		{name: "active image", body: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
		{name: "too many bytes", body: bytes.Repeat([]byte{0}, customFaviconMax+1)},
		{name: "oversized dimensions", body: faviconPNG(t, 257)},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{CheckRedirect: customFaviconRedirect, Transport: faviconRoundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.Scheme != "https" || req.URL.Host != "example.com" || req.Method != http.MethodGet {
					t.Fatal("request left the approved HTTPS origin")
				}
				if test.redirect != "" && req.URL.Path == "/favicon.ico" {
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {test.redirect}}, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/octet-stream"}}, Body: io.NopCloser(bytes.NewReader(test.body)), ContentLength: -1}, nil
			})}
			data := requestCustomFavicon(context.Background(), client, "example.com")
			if (data != "") != test.ok || data != "" && !strings.HasPrefix(data, "data:image/png;base64,") {
				t.Fatalf("unexpected icon result (present = %t)", data != "")
			}
		})
	}
}

func TestCustomFaviconICO(t *testing.T) {
	frame := faviconPNG(t, 16)
	data := make([]byte, 22)
	data[2], data[4], data[6], data[7] = 1, 1, 16, 16
	binary.LittleEndian.PutUint32(data[14:18], uint32(len(frame)))
	binary.LittleEndian.PutUint32(data[18:22], uint32(len(data)))
	data = append(data, frame...)
	if !strings.HasPrefix(customFaviconDataURL(data), "data:image/x-icon;base64,") {
		t.Fatal("ICO with PNG frame was rejected")
	}
	binary.LittleEndian.PutUint32(data[18:22], ^uint32(0))
	if customFaviconDataURL(data) != "" {
		t.Fatal("accepted out-of-bounds icon frame")
	}
}

func TestCustomFaviconLifecycle(t *testing.T) {
	env := newEnv(t)
	request := previewBody("My routes", [2]string{"routes.bat", discordBat})
	request["primaryDomain"] = "https://example.com/path"
	env.wantErr(env.call("POST", "/api/routes/custom-preview.cgi", request), 400, "PRIMARY_DOMAIN_INVALID")

	icon := customRouteIcon{Domain: "example.com", DataURL: customFaviconDataURL(faviconPNG(t, 16))}
	previewWith := func(icon customRouteIcon) obj {
		t.Helper()
		report, err := env.e.userPreviewWithIcon(request, nil, func() customRouteIcon { return icon })
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	save := func(report obj, id any) string {
		t.Helper()
		result := env.mustOK(env.call("POST", "/api/routes/custom-commit.cgi", obj{"token": report["token"], "name": "My routes", "bundleId": id}))
		return str(result, "bundleId")
	}
	id := save(previewWith(icon), nil)
	assertIcon := func(want customRouteIcon) {
		t.Helper()
		sum := env.mustOK(env.get("/api/routes/custom-summary.cgi"))
		bundle := sum["bundles"].([]any)[0].(obj)
		if got := customIconFromReport(sub(bundle, "customImport")); got != want {
			t.Fatalf("saved icon mismatch: domain %q, has image %t", got.Domain, got.DataURL != "")
		}
	}
	assertIcon(icon)
	env.mustOK(env.post("/api/routes/custom-validate.cgi?bundleId=" + id))
	assertIcon(icon)
	save(previewWith(customRouteIcon{Domain: icon.Domain}), id)
	assertIcon(icon)

	saved, err := env.e.backupExport()
	if err != nil {
		t.Fatal(err)
	}
	backup := saved.(routesBackup)
	if len(backup.Custom) != 1 || backup.Custom[0].Icon == nil || *backup.Custom[0].Icon != icon {
		t.Fatal("backup omitted the favicon")
	}
	raw, err := json.Marshal(backup)
	if err != nil {
		t.Fatal(err)
	}
	save(previewWith(customRouteIcon{}), id)
	assertIcon(customRouteIcon{})

	stage, err := compat.NewBackupStage(env.d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.backupStage(compat.WithFence(context.Background()), raw, stage); err != nil {
		t.Fatal(err)
	}
	staged := newEngine(stage.St)
	state, ok := readObj(staged.stateFile(id))
	if !ok || customIconFromReport(sub(state, "customImport")) != icon {
		t.Fatal("staged restore lost the favicon")
	}
	assertIcon(customRouteIcon{})
}
