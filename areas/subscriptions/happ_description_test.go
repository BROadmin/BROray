package subscriptions

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestHappDescriptionPersistsAcrossRefresh(t *testing.T) {
	e := newEnv(t)
	link, _, _ := strings.Cut(linkA, "#")
	p := newProvider(t, link+"#Node?serverDescription="+base64.RawURLEncoding.EncodeToString([]byte("Первое описание")))
	subID := e.create(t, p.URL, "")
	if err := e.refreshSync(t, subID); err != nil {
		t.Fatal(err)
	}
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatal("expected one persisted server")
	}
	rec, err := servers.ReadRecord(e.d, ids[0])
	if err != nil || rec["serverDescription"] != "Первое описание" || rec["name"] != "Node" {
		t.Fatal("initial description did not survive the subscription write", err)
	}
	p.set(link + "#Node?serverDescription=" + base64.RawStdEncoding.EncodeToString([]byte("Новое описание")))
	if err := e.refreshSync(t, subID); err != nil {
		t.Fatal(err)
	}
	if next := liveIDs(t, e); len(next) != 1 || next[0] != ids[0] {
		t.Fatal("presentation change replaced the stored server identity")
	}
	updated, err := servers.ReadRecord(e.d, ids[0])
	if err != nil || updated["serverDescription"] != "Новое описание" || configHash(rec) != configHash(updated) {
		t.Fatal("description refresh lost text or changed runtime content", err)
	}
	p.set(link + "#Node?serverDescription=!")
	if err := e.refreshSync(t, subID); err == nil {
		t.Fatal("malformed replacement description was accepted")
	}
	protected, err := servers.ReadRecord(e.d, ids[0])
	if err != nil || protected["serverDescription"] != "Новое описание" {
		t.Fatal("failed refresh changed the working record", err)
	}

	for _, protocol := range []string{"vless", "vmess", "trojan", "shadowsocks", "socks", "http", "wireguard", "hysteria"} {
		t.Run("json/"+protocol, func(t *testing.T) {
			out := parserCoverageBase(protocol)
			body := fmt.Sprintf(`{"remarks":"Node","meta":{"serverDescription":"Описание JSON"},"outbounds":[%s]}`, mustHappJSON(t, out))
			input, parseErr := extractNodes([]byte(body), newMetadata())
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			stage, stageErr := stageNodes("description", input, true, nil)
			if stageErr != nil || len(stage.Records) != 1 || stage.Records[0]["serverDescription"] != "Описание JSON" {
				t.Fatal("failed to retain description from native JSON", stageErr)
			}
		})
	}
}

func mustHappJSON(t *testing.T, data map[string]any) string {
	t.Helper()
	bytes, err := servers.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return string(bytes)
}
