package servers

import (
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/BROadmin/broray/modules/reserve"
)

const dualObserverSource = `{
 "remarks":"Dual observer fixture",
 "outbounds":[{"tag":"deny","protocol":"blackhole"},
  {"tag":"vpn-a","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11081}]}},
  {"tag":"vpn-b","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11082}]}},
  {"tag":"reserve","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11086}]}}],
 "routing":{"rules":[{"type":"field","inboundTag":["socks"],"balancerTag":"rotation"}],
  "balancers":[{"tag":"rotation","selector":["vpn-"],"fallbackTag":"reserve","strategy":{"type":"leastPing"}}]},
 "observatory":{"subjectSelector":["vpn-a"],"probeURL":"https://www.gstatic.com/generate_204","probeInterval":"10s"},
 "burstObservatory":{"subjectSelector":["vpn-b"],"pingConfig":{"destination":"https://cp.cloudflare.com/generate_204","interval":"10s","sampling":1,"timeout":"5s"}}}`

func TestBalancedObserverChoiceManualImport(t *testing.T) {
	for _, strategy := range []string{"leastPing", "leastLoad"} {
		t.Run(strategy, func(t *testing.T) {
			env := newEnv(t)
			uri := strings.Replace(dualObserverSource, "leastPing", strategy, 1)
			uri = strings.Replace(uri, `"port":11081`, `"port":11081,"users":[{"user":"hidden-user-fixture","pass":"hidden-password-fixture"}]`, 1)
			request := func(uri string, preview bool, observer any) resp {
				t.Helper()
				body := map[string]any{"uri": uri, "preview": preview}
				if observer != nil {
					body["observer"] = observer
				}
				data, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return call(t, "POST", "/api/servers/import.cgi", string(data), nil)
			}
			pending := request(uri, true, nil)
			choices, _ := get(pending.Body, "data", "observerChoices").([]any)
			if pending.Code != 200 || len(choices) != 2 || get(pending.Body, "data", "canonical") != nil {
				t.Fatalf("dual profile must return two choices before confirmation: %v", pending.Body)
			}
			if selected := request(uri, false, nil); selected.Code == 200 {
				t.Fatal("an observer was silently chosen at import")
			}
			if plain := request(strings.Replace(uri, `"remarks":`, `"observer":"observatory","remarks":`, 1), false, nil); plain.Code == 200 {
				t.Fatal("the source cannot confirm a choice for the user")
			}
			if invalid := request(uri, true, "different"); invalid.Code != 400 || errCode(invalid) != "PROFILE_OBSERVER_INVALID" {
				t.Fatalf("unexpected result for unknown observer: %v", invalid.Body)
			}
			if ids, _ := RecordIDs(env.d); len(ids) != 0 || len(env.applied) != 0 {
				t.Fatal("preview or failed confirmation changed records or Xray")
			}
			for i, observer := range []string{"observatory", "burstObservatory"} {
				if get(choices[i], "id") != observer || get(choices[i], "available") != true {
					t.Fatalf("invalid choice description: %v", choices[i])
				}
				encoded := base64.StdEncoding.EncodeToString([]byte(uri))
				preview := request(encoded, true, observer)
				if preview.Code != 200 || len(asString(get(preview.Body, "data", "canonical"))) != 64 || get(preview.Body, "data", "xrayProfile", "observer") != observer {
					t.Fatalf("selected profile was not confirmed: %v", preview.Body)
				}
				commit := request(uri, false, observer)
				id := asString(get(commit.Body, "data", "id"))
				if commit.Code != 200 || id == "" {
					t.Fatalf("selected profile failed to save: %v", commit.Body)
				}
				details := call(t, "GET", "/api/servers/details.cgi?id="+id, "", nil)
				for _, view := range []resp{preview, details} {
					groups, _ := get(view.Body, "data", "xrayProfile", "groups").([]any)
					if len(groups) != 1 || get(groups[0], "strategy") != strategy ||
						!jsonEq(get(groups[0], "candidateCount"), 2) || !jsonEq(get(groups[0], "observedCount"), 1) ||
						get(groups[0], "fallback") != "vpn" {
						t.Fatalf("incorrect managed group summary: %v", groups)
					}
					for _, private := range []string{"hidden-user-fixture", "hidden-password-fixture", "vpn-a", "gstatic.com", "cloudflare.com"} {
						if strings.Contains(view.Raw, private) {
							t.Fatalf("unexpected private profile field in public response: %s", private)
						}
					}
				}
				record, err := readRecordFile(RecordPath(env.d, id))
				if err != nil {
					t.Fatal(err)
				}
				base, err := XrayConfig(record, GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "choice fixture")
				if err != nil {
					t.Fatal(err)
				}
				var decoded map[string]any
				if err := json.Unmarshal(base, &decoded); err != nil {
					t.Fatal(err)
				}
				if !has(decoded, observer) || has(decoded, "observatory") == has(decoded, "burstObservatory") {
					t.Fatal("emitted more or fewer observers than the user selected")
				}
				endpoint := netip.MustParseAddrPort("127.0.0.1:11084")
				if _, err := reserve.AttachHealthInbound(base, endpoint); err != nil {
					t.Fatal(err)
				}
				t.Logf("BR_CHOICE_%s-%s=%s", strategy, observer, base64.StdEncoding.EncodeToString(base))
			}
		})
	}
}
