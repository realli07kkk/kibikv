package reader

import "testing"

func TestResumeAcknowledgement(t *testing.T) {
	s := syncStandaloneReaderStat{Status: kSyncAof, ReplID: "same", RDBApplied: true, AofReceivedOffset: 30, AofSentOffset: 30, AofAppliedOffset: 30}
	if !s.resumable() {
		t.Fatal("confirmed checkpoint refused")
	}
	for i, change := range []func(*syncStandaloneReaderStat){
		func(x *syncStandaloneReaderStat) { x.AofReceivedOffset++ },
		func(x *syncStandaloneReaderStat) { x.AofSentOffset-- },
		func(x *syncStandaloneReaderStat) { x.AofAppliedOffset-- },
		func(x *syncStandaloneReaderStat) { x.CutoverOffset = new(int64) },
		func(x *syncStandaloneReaderStat) { x.Status = kSyncRdb },
		func(x *syncStandaloneReaderStat) { x.RDBApplied = false },
		func(x *syncStandaloneReaderStat) { x.ReplID = "" },
	} {
		x := s
		change(&x)
		if x.resumable() {
			t.Fatal(i)
		}
	}
	s.Recovering = true
	r := &syncStandaloneReader{stat: s, opts: &SyncReaderOptions{TrackApplied: true}}
	if _, _, ok := r.Progress(); ok || r.StatusConsistent() {
		t.Fatal("recovery allowed cutover")
	}
}
