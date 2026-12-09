package compat

import "testing"

func TestReserveSourcesArePublicInQueueAndOperation(t *testing.T) {
	for _, tc := range []struct{ source, expected string }{
		{"RESERVE_MONITOR", "RESERVE_MONITOR"},
		{SourceReserveRearmOwner, SourceReserveRearmOwner},
		{"unrecognized-source", "UNKNOWN"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			queue := testDeps(t).Queue
			queue.Define(ActionSpec{Name: ReserveSwitchAction, Type: "server_operation"})
			req, _, err := queue.Submit(ReserveSwitchAction, ReserveOperationTarget, tc.source, "fixture", "00000000000000000000000000000001")
			if err != nil {
				t.Fatal(err)
			}
			rows := queue.QueueRows()
			if len(rows) != 1 || rows[0]["source"] != tc.expected {
				t.Errorf("queue source should be %s", tc.expected)
			}
			op := queue.StartOperation("", "server_operation", ReserveSwitchAction, tc.source, "protected", req.RequestID)
			if got := op.Public()["source"]; got != tc.expected {
				t.Errorf("operation source got %v, want %s", got, tc.expected)
			}
		})
	}
}
