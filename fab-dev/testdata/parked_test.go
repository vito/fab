package fab

import "testing"

func TestSeedParked(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seedParkedReview(t, st, "atlas/restack", 11, false)
	seedParkedReview(t, st, "atlas/draft", 1, true)
	seedGateQuestion(t, st, "atlas/capped", 1, true, "gate-cap")
}
