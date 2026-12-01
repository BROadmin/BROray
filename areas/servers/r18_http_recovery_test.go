package servers

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
)

func TestR18ManualRecoverySurvivesHTTPDisconnect(t *testing.T) {
	f, desc := reserveModeQueueFixture(t)
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	prefs, err := readReservePreferences(f.e.d)
	if err != nil {
		t.Fatal(err)
	}
	refuse := true
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error {
		if refuse {
			return errors.New("metadata temporarily unavailable")
		}
		*desc = "BROray - A"
		return nil
	}
	if err = f.e.s.enableReserve(compat.WithFence(f.e.d.Ctx), prefs.Revision); !errors.Is(err, errReserveTransactionPending) {
		t.Fatal("fixture did not retain transaction", err)
	}
	if err = f.e.d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	before := f.process.RuntimeSnapshot()
	refuse = false
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	request := httptest.NewRequest("POST", "http://example.com/api/servers/reserve-recover.cgi", strings.NewReader("{}")).WithContext(canceled)
	request.Header.Set("Origin", "http://example.com")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-BROray-Request", "operations")
	response := httptest.NewRecorder()
	if !cgi.Serve(response, request, request.URL.Path, nil) {
		t.Fatal("unregistered endpoint")
	}
	if response.Code != 200 || f.e.d.Lock.Busy() {
		t.Fatalf("HTTP disconnect aborted accepted recovery: %d %s", response.Code, response.Body.String())
	}
	if f.process.RuntimeSnapshot() != before {
		t.Fatal("metadata rollback replaced runtime")
	}
	again := call(t, "POST", "http://example.com/api/servers/reserve-recover.cgi", "{}", map[string]string{"Origin": "http://example.com", "Content-Type": "application/json", "X-BROray-Request": "operations"})
	if again.Code != 200 || f.process.RuntimeSnapshot() != before {
		t.Fatal("repeat recovery performed work", again.Raw)
	}
}
