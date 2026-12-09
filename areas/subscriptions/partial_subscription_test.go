package subscriptions

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestSubscriptionRefreshRejectsPartialResponse(t *testing.T) {
	const prefix = linkA + "\n"
	const full = prefix + linkC + "\n"
	rangeHeader := fmt.Sprintf("bytes 0-%d/%d", len(prefix)-1, len(full))
	cases := []struct {
		name    string
		status  int
		headers map[string]string
	}{
		{"206-with-range", http.StatusPartialContent, map[string]string{"Content-Range": rangeHeader}},
		{"206-without-range", http.StatusPartialContent, nil},
		{"200-with-range", http.StatusOK, map[string]string{"Content-Range": rangeHeader}},
		{"200-short-read", http.StatusOK, map[string]string{"Content-Length": strconv.Itoa(len(full))}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			p := newProvider(t, full)
			id := e.create(t, p.URL, "")
			if err := e.refreshSync(t, id); err != nil {
				t.Fatal(err)
			}
			before := liveIDs(t, e)
			if len(before) != 2 {
				t.Fatalf("initial roster has %d servers, want 2", len(before))
			}
			hashes := make(map[string]string, len(before))
			for _, serverID := range before {
				record, err := servers.ReadRecord(e.d, serverID)
				if err != nil {
					t.Fatal(err)
				}
				hashes[serverID] = configHash(record)
			}

			p.mu.Lock()
			p.body, p.status, p.headers = prefix, tc.status, tc.headers
			p.mu.Unlock()
			var failure *subErr
			if err := e.refreshSync(t, id); !errors.As(err, &failure) || failure.Code != "HTTP_ERROR" {
				t.Errorf("incomplete refresh error = %v, want HTTP_ERROR", err)
			}
			if p.header(1).Get("Range") != "" {
				t.Error("subscription client requested a byte range")
			}
			if ids := liveIDs(t, e); !slices.Equal(ids, before) {
				t.Errorf("incomplete refresh changed the working roster: %d servers left", len(ids))
			}
			for serverID, hash := range hashes {
				record, err := servers.ReadRecord(e.d, serverID)
				if err != nil || configHash(record) != hash {
					t.Error("incomplete refresh changed a working server configuration")
				}
			}

			p.mu.Lock()
			p.body, p.status, p.headers = prefix+"trojan://fixture@new.example:443#New\n", http.StatusOK, nil
			p.mu.Unlock()
			if err := e.refreshSync(t, id); err != nil {
				t.Fatalf("next complete refresh failed: %v", err)
			}
			ids := liveIDs(t, e)
			if len(ids) != 2 || slices.Equal(ids, before) {
				t.Fatal("next complete refresh did not replace the obsolete server")
			}
		})
	}
}
