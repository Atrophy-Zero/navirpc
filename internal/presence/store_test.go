package presence

import "testing"

func TestIntentStore_StampsOldIntentOnAcceptedPlay(t *testing.T) {
	h := newCutover(t)
	h.must(h.store.Set("v2:intent:u", []byte(`{
		"Epoch":"b-load","Seq":4,"Playing":true,"Displaced":null,
		"Report":{"Player":"phone","TrackID":"one","State":"starting","AtMs":99000,"PositionMs":0,"Rate":1,
		"Track":{"Title":"One","Artist":"Artist","AlbumArtist":"","Album":"","RGID":"","AlbumID":"","DurationMs":30000}}
	}`)))
	i := h.intentRecord()
	if i.Seq != 4 || i.PlaySeq != 0 || !i.Playing || i.Report.Track.Title != "One" {
		t.Fatalf("unstamped intent: %+v", i)
	}
	r := i.Report
	r.AtMs, r.State = 100_000, "playing"
	next, accepted := ApplyReport(i, r, "b-load")
	if !accepted || next.Seq != 5 || next.PlaySeq != 5 || next.Report != r {
		t.Fatalf("first accepted play: %+v accepted=%v", next, accepted)
	}
}
