package runnotification

import "testing"

func TestKindValuesMatchDurableRunLedger(t *testing.T) {
	tests := []struct {
		name string
		kind string
		want string
	}{
		{"completed", RunNotifyCompleted, "completed"},
		{"failed", RunNotifyFailed, "failed"},
		{"cancelled", RunNotifyCancelled, "cancelled"},
		{"stopped", RunNotifyStopped, "stopped"},
		{"waiting input", RunNotifyWaitingInput, "waiting_input"},
		{"stall", RunNotifyStall, "stall"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.kind != test.want {
				t.Fatalf("durable notification kind = %q, want %q", test.kind, test.want)
			}
		})
	}
}
