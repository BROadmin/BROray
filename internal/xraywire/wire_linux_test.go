package xraywire

import (
	"bytes"
	"encoding/json"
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
