package pushresult

import "testing"

func TestOutcomeSortedTargets(t *testing.T) {
	outcome := &Outcome{}
	outcome.Add("harmony", StatusStored)
	outcome.Add("ios", StatusSucceeded)

	got := outcome.SortedTargets()
	if len(got) != 2 {
		t.Fatalf("SortedTargets() len = %d, want 2", len(got))
	}
	if got[0].Platform != "harmony" || got[1].Platform != "ios" {
		t.Fatalf("SortedTargets() order = %q,%q, want harmony,ios", got[0].Platform, got[1].Platform)
	}

	got[0].Status = StatusFailed
	if outcome.Targets[0].Status != StatusStored {
		t.Fatalf("SortedTargets() aliases outcome targets")
	}
}

func TestOutcomeCounts(t *testing.T) {
	outcome := &Outcome{Targets: []Target{
		{Platform: "ios", Status: StatusSucceeded},
		{Platform: "harmony", Status: StatusFailed},
	}}
	if !outcome.HasFailed() {
		t.Fatal("HasFailed() = false, want true")
	}
	if !outcome.HasSuccessfulWork() {
		t.Fatal("HasSuccessfulWork() = false, want true")
	}
}
