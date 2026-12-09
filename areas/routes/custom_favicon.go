package routes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const customFaviconMax = 24 << 10

type customRouteIcon struct {
	Domain  string `json:"domain"`
	DataURL string `json:"dataURL,omitempty"`
}

func loadCustomFavicon(ctx context.Context, domain string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addresses, failure := premiumAddresses(ctx, domain)
	if failure != "" {
		return ""
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	client := &http.Client{Transport: premiumTransport(domain, addresses, dialer.DialContext),
		CheckRedirect: customFaviconRedirect}
	return requestCustomFavicon(ctx, client, domain)
}

func customFaviconRedirect(next *http.Request, via []*http.Request) error {
	if len(via) >= 3 || next.URL.Scheme != "https" || next.URL.Host != via[0].URL.Host || next.URL.User != nil {
		return http.ErrUseLastResponse
	}
	return nil
}

func requestCustomFavicon(ctx context.Context, client *http.Client, domain string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/favicon.ico", nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > customFaviconMax {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, customFaviconMax+1))
	if err != nil {
		return ""
	}
	return customFaviconDataURL(data)
}

func customFaviconDataURL(data []byte) string {
	if len(data) == 0 || len(data) > customFaviconMax {
		return ""
	}
	kind := http.DetectContentType(data)
	switch kind {
	case "image/png", "image/jpeg", "image/gif":
		config, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 256 || config.Height > 256 {
			return ""
		}
		if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
			return ""
		}
	case "image/x-icon":
		if !validCustomICO(data) {
			return ""
		}
	default:
		return ""
	}
	return "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func validCustomICO(data []byte) bool {
	if len(data) < 6 || !bytes.Equal(data[:4], []byte{0, 0, 1, 0}) {
		return false
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	directoryEnd := 6 + 16*count
	if count < 1 || count > 16 || directoryEnd > len(data) {
		return false
	}
	for start := 6; start < directoryEnd; start += 16 {
		entry := data[start : start+16]
		size := uint64(binary.LittleEndian.Uint32(entry[8:12]))
		offset := uint64(binary.LittleEndian.Uint32(entry[12:16]))
		if size < 8 || offset < uint64(directoryEnd) || offset+size > uint64(len(data)) {
			return false
		}
		frame := data[offset : offset+size]
		if bytes.HasPrefix(frame, []byte("\x89PNG\r\n\x1a\n")) {
			if customFaviconDataURL(frame) == "" {
				return false
			}
		} else if size < 40 || binary.LittleEndian.Uint32(frame[:4]) != 40 ||
			binary.LittleEndian.Uint32(frame[4:8]) > 256 || binary.LittleEndian.Uint32(frame[8:12]) > 512 {
			return false
		}
	}
	return true
}

func customIconFromReport(report obj) customRouteIcon {
	return customRouteIcon{Domain: str(report, "primaryDomain"), DataURL: str(report, "faviconDataURL")}
}

func (icon customRouteIcon) valid() bool {
	if icon.Domain == "" {
		return icon.DataURL == ""
	}
	if name, ok := premiumDomain(icon.Domain); !ok || name != icon.Domain {
		return false
	}
	if icon.DataURL == "" {
		return true
	}
	_, encoded, sep := strings.Cut(icon.DataURL, ";base64,")
	if !sep || len(encoded) > base64.StdEncoding.EncodedLen(customFaviconMax) {
		return false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && customFaviconDataURL(data) == icon.DataURL
}

func (icon customRouteIcon) apply(report obj) {
	report["primaryDomain"] = icon.Domain
	if icon.DataURL != "" {
		report["faviconDataURL"] = icon.DataURL
	}
}
