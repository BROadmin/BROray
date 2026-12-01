package servers

import (
	"os"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
)

func TestR17LegacyModeRevisionCannotReplayAfterUpgrade(t *testing.T) {
	e := newEnv(t)
	id := e.addServer(t, "trojan://test@127.0.0.1:4#Original")
	if err := compat.WriteJSON(reservePreferencesFile(e.d), reservePreferences{1, false, id, []string{}, nil}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(reservePreferencesFile(e.d))
	if err != nil {
		t.Fatal(err)
	}
	legacy := compat.SHA256Hex(append([]byte("reserve-file\x00"), before...))
	prefs, err := readReservePreferences(e.d)
	if err != nil || prefs.Revision == legacy {
		t.Fatal("legacy opaque revision still authorizes a new request", err)
	}
	nonce := compat.RandHex(16)
	r := reserveModeRequest(t, true, legacy, nonce)
	if r.Code != 409 || errCode(r) != "SETTINGS_CHANGED" {
		t.Fatal(r.Raw)
	}
	if _, known := e.d.Queue.Lookup(nonce); known {
		t.Fatal("legacy request was admitted with a fabricated receipt")
	}
	after, err := os.ReadFile(reservePreferencesFile(e.d))
	if err != nil || string(after) != string(before) || len(e.applied) != 0 {
		t.Fatal("legacy replay changed user state", err)
	}
}
