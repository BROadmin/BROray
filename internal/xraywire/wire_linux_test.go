package xraywire

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestFleetWire(t *testing.T) {
	for _, s := range []string{`{"vnext":[]}`, `{"vnext":[{},{}]}`, `{"vnext":[{"users":[{},{}]}]}`, `{"vnext":[{"users":[{"alterId":1}]}]}`, `{"address":"a","vnext":[{"address":"b","users":[{}]}]}`, `{"servers":[],"servers":[]}`} {
		if _, err := Project([]byte(`{"outbounds":[{"protocol":"vmess","settings":` + s + `}]}`)); err == nil {
			t.Fatal("ambiguous profile accepted")
		}
	}
	raw := []byte(`{"outbounds":[{"protocol":"vmess","settings":{"vnext":[{"address":"example.org","port":443,"users":[{"id":"id","alterId":0}]}]},"mux":{"enabled":true,"concurrency":4,"xudpConcurrency":2,"xudpProxyUDP443":"skip"}}],"routing":{"rules":[]}}`)
	got, err := Project(raw)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Outbounds []struct {
			Settings struct {
				Multiplex struct {
					MaxInnerConns, XudpMaxInnerConns int
					XudpProxyUDP443                  string
				}
			}
		}
	}
	if json.Unmarshal(got, &o) != nil || len(o.Outbounds) != 1 {
		t.Fatal("projection")
	}
	m := o.Outbounds[0].Settings.Multiplex
	if m.MaxInnerConns != 4 || m.XudpMaxInnerConns != 2 || m.XudpProxyUDP443 != "skip" || bytes.Contains(got, []byte("alterId")) || !bytes.Contains(got, []byte("routing")) {
		t.Fatal("lost mux or routing")
	}
	twice, err := Project(got)
	if err != nil || !bytes.Equal(got, twice) {
		t.Fatal("changed flat profile")
	}
}

func TestOfficial3516Members(t *testing.T) {
	// Both MIPS archives include a separate soft-float executable.
	for digest, size := range map[string]int64{
		"baa3c10832fd2c53b7a0c113c7130c3db373b7b1b9804bef9f82159cd9e76673": 34406524, // Xray-linux-arm64-v8a.zip xray
		"fe0452bc7a5a4d1c9066a8bbb21bca3a2e4f391b39eb16d3e80ca9153888cca4": 35979388, // Xray-linux-arm32-v7a.zip xray
		"360dbcc3e3afe7d80458dba6a56d6158e32cacd7007b1e2b91cf0f17c1430aee": 36110491, // Xray-linux-mips32.zip xray
		"510a21f01e30731d7ce4911148707e28934cc48c2e9afe888e3ecc03207bdc40": 36176027, // Xray-linux-mips32.zip xray_softfloat
		"9c0adb514dc013b60c455238573b67ce9f073573192b97b214bad88c17f496f4": 36110491, // Xray-linux-mips32le.zip xray
		"8da5a34bdf8650602d7fb67c01f7c7e0eeff6b012bb9272fbcf754c4cb229cdf": 36176027, // Xray-linux-mips32le.zip xray_softfloat
		"ef3092f3fd22a027102a4bada7119a5e4741f8eccc3f182be44d30490cb8d956": 36991100, // Xray-linux-64.zip xray

	} {
		if official[digest] != size {
			t.Errorf("wrong or missing executable identity: %s", digest)
		}
	}
}

func TestOfficial3516Descriptor(t *testing.T) {
	path := os.Getenv("BRORAY_TEST_CORE_3516")
	if path == "" {
		t.Skip("requires the official Xray 26.12.31 executable")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(t.TempDir(), "xray-")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		t.Fatal(err)
	}
	if !ModernFile(f) {
		t.Fatal("official executable not recognized")
	}
	if pos, err := f.Seek(0, 1); err != nil || pos != int64(len(raw)) {
		t.Fatal("descriptor offset changed")
	}
	if _, err := f.WriteAt([]byte{raw[0] ^ 1}, 0); err != nil {
		t.Fatal(err)
	}
	if ModernFile(f) {
		t.Fatal("accepted modified executable of identical length")
	}
}
