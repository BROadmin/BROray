package servers

import (
	"github.com/BROadmin/broray/internal/compat"
	"os"
	"strings"
	"testing"
)

func TestR17SelectionNonceSurvivesMutableState(t *testing.T) {
	for _, mode := range []string{"promote", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			target := e.addServer(t, "trojan://test@127.0.0.1:4#Target")
			revision := strings.Repeat("a", 64)
			nonce := strings.Repeat("b", 32)
			hash, err := fileSHA256(RecordPath(e.d, target))
			if err != nil {
				t.Fatal(err)
			}
			request, _, err := e.d.Queue.Submit(compat.ReserveSelectAction, target, "USER", revision+":"+hash+":"+mode+":", nonce)
			if err != nil {
				t.Fatal(err)
			}
			// The admitted request is authoritative even after commit changes its
			// roster revision/mode, or a later legitimate action removes the record.
			if err = compat.WriteJSON(reservePreferencesFile(e.d), reservePreferences{1, false, target, nil, nil}); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(RecordPath(e.d, target)); err != nil {
				t.Fatal(err)
			}
			response := confirmedReserveRequest(t, target, mode, "", revision, nonce)
			if response.Code != 202 || response.Body["requestId"] != request.RequestID {
				t.Fatal("same nonce lost receipt after mutable state changed", response.Code, response.Raw)
			}
			if len(e.d.Queue.QueueRows()) != 1 || len(e.applied) != 0 {
				t.Fatal("receipt replay executed another action")
			}
			// Each wire field remains bound to the original request.
			cases := []struct{ id, mode, remove, rev string }{
				{target, mode, "", strings.Repeat("c", 64)},
				{target, map[string]string{"promote": "ordinary", "ordinary": "promote"}[mode], "", revision},
				{target, mode, target, revision},
				{"manual-other", mode, "", revision},
			}
			for _, tc := range cases {
				r := confirmedReserveRequest(t, tc.id, tc.mode, tc.remove, tc.rev, nonce)
				if r.Code == 202 {
					t.Fatal("mismatched payload got receipt", r.Raw)
				}
			}
			fresh := confirmedReserveRequest(t, target, mode, "", revision, strings.Repeat("d", 32))
			if fresh.Code == 202 {
				t.Fatal("unseen stale request admitted", fresh.Raw)
			}
			alias := strings.Repeat("e", 32)
			_, coalesced, err := e.d.Queue.Submit(compat.ReserveSelectAction, target, "USER", request.Context, alias)
			if err != nil || !coalesced {
				t.Fatal(err, coalesced)
			}
			r := confirmedReserveRequest(t, target, mode, "", revision, alias)
			if r.Code != 202 || r.Body["requestId"] != request.RequestID || r.Body["coalesced"] != true {
				t.Fatal("alias replay lost original receipt", r.Raw)
			}
			// A nonce belonging to another action/source must never be accepted.
			for _, source := range []string{"AUTO"} {
				n := strings.Repeat("f", 32)
				_, _, err = e.d.Queue.Submit(compat.ReserveSelectAction, target, source, request.Context, n)
				if err != nil {
					t.Fatal(err)
				}
				r = confirmedReserveRequest(t, target, mode, "", revision, n)
				if r.Code == 202 {
					t.Fatal("foreign source nonce accepted", r.Raw)
				}
			}
			otherNonce := strings.Repeat("1", 32)
			_, _, err = e.d.Queue.Submit(compat.ReserveModeAction, target, "USER", request.Context, otherNonce)
			if err != nil {
				t.Fatal(err)
			}
			other := confirmedReserveRequest(t, target, mode, "", revision, otherNonce)
			if other.Code == 202 || other.Body["errorCode"] != "REQUEST_MISMATCH" {
				t.Fatal("foreign action nonce accepted", other.Raw)
			}
		})
	}
}
