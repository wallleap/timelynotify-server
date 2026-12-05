package mcpnotify

import (
	"strings"
	"testing"

	"github.com/wallleap/timelynotify-server/internal/pushresult"
)

func TestFormatNotifyOutcome(t *testing.T) {
	tests := []struct {
		name    string
		outcome *pushresult.Outcome
		want    string
	}{
		{
			name: "single platform delivered",
			outcome: &pushresult.Outcome{Targets: []pushresult.Target{
				{Platform: "ios", Status: pushresult.StatusSucceeded},
			}},
			want: "Notification delivered: iOS delivered",
		},
		{
			name: "passive harmony is not described as pushed",
			outcome: &pushresult.Outcome{Targets: []pushresult.Target{
				{Platform: "harmony", Status: pushresult.StatusStored},
			}},
			want: "Notification stored for HarmonyOS sync (passive); no push channel was invoked",
		},
		{
			name: "mixed delivered and passive",
			outcome: &pushresult.Outcome{Targets: []pushresult.Target{
				{Platform: "ios", Status: pushresult.StatusSucceeded},
				{Platform: "harmony", Status: pushresult.StatusStored},
			}},
			want: "Notification accepted: HarmonyOS stored for sync (passive); iOS delivered",
		},
		{
			name: "partial platform success is explicit",
			outcome: &pushresult.Outcome{Targets: []pushresult.Target{
				{Platform: "ios", Status: pushresult.StatusSucceeded},
				{Platform: "harmony", Status: pushresult.StatusFailed},
			}},
			want: "Notification partially delivered: HarmonyOS failed; iOS delivered",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatNotifyOutcome(tt.outcome); got != tt.want {
				t.Fatalf("FormatNotifyOutcome() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatDeleteOutcome(t *testing.T) {
	outcome := &pushresult.Outcome{Targets: []pushresult.Target{
		{Platform: "ios", Status: pushresult.StatusSucceeded},
		{Platform: "harmony", Status: pushresult.StatusFailed},
	}}
	got := FormatDeleteOutcome(outcome)
	if !strings.HasPrefix(got, "Notification deletion partially accepted:") {
		t.Fatalf("FormatDeleteOutcome() = %q, want partial deletion prefix", got)
	}
	if !strings.Contains(got, "HarmonyOS failed") || !strings.Contains(got, "iOS deletion signal sent") {
		t.Fatalf("FormatDeleteOutcome() missing platform details: %q", got)
	}
}
