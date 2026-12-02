package keenetic

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type wanRCIFixture struct {
	Transport
	body string
}

func (s wanRCIFixture) Show(ctx context.Context, path string, out any) error {
	if path != "show/interface" {
		return errors.New("unexpected RCI request")
	}
	return json.Unmarshal([]byte(s.body), out)
}

func TestR3511ActiveWANUsesExactNativeSystemName(t *testing.T) {
	const ethernet = `"GigabitEthernet1":{"id":"GigabitEthernet1","type":"GigabitEthernet","global":true,"defaultgw":true,"link":"up","state":"up","connected":"yes"}`
	const ppp = `"PPPoE0":{"id":"PPPoE0","type":"PPPoE","global":true,"defaultgw":true,"link":"up","state":"up","connected":"yes"}`
	const proxy = `"Proxy0":{"id":"Proxy0","type":"Proxy","global":true,"defaultgw":true,"link":"up","state":"up","connected":"yes"}`
	path := filepath.Join(t.TempDir(), "ndmc")
	const nativeStub = `#!/bin/sh
[ "$1" = "-c" ] && [ "$2" = "show interface GigabitEthernet1 system-name" ] || exit 9
printf 'system-name: eth3\n'
`
	if err := os.WriteFile(path, []byte(nativeStub), 0700); err != nil {
		t.Fatal(err)
	}
	ndmc := &NDMC{Binary: path, Timeout: time.Second}
	got, err := ndmc.ActiveWANInterface(context.Background(), wanRCIFixture{body: "{" + ethernet + "," + proxy + "}"})
	if err != nil || got != (WANInterface{ID: "GigabitEthernet1", SystemName: "eth3"}) {
		t.Fatalf("WAN binding: %+v, %v", got, err)
	}
	for _, data := range []string{"{" + ethernet + "," + ppp + "}", "{" + proxy + "}",
		`{"eth; erase":{"id":"eth; erase","type":"Ethernet","global":true,"defaultgw":true,"link":"up","state":"up","connected":"yes"}}`,
		`{"GigabitEthernet1":{"id":"GigabitEthernet1","type":"Ethernet","global":true,"defaultgw":true,"link":"down","state":"down","connected":"no"}}`} {
		if got, err := ndmc.ActiveWANInterface(context.Background(), wanRCIFixture{body: data}); !errors.Is(err, ErrWANUnverified) || got != (WANInterface{}) {
			t.Fatalf("unverified source admitted: %+v, %v", got, err)
		}
	}
	for _, data := range []string{"system-name: lo", "system-name: ../eth3", "system-name: eth3\nsystem-name: eth2", "name: eth3"} {
		if got := wanSystemName([]byte(data)); got != "" {
			t.Fatalf("unverified system name %q accepted from %q", got, data)
		}
	}
}
