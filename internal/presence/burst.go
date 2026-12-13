package presence

const skipQuietMs int64 = 2_000

type skipBurst struct {
	Binding  bindingID
	ChangeMs int64
	UntilMs  int64 `json:",omitzero"`
}

func (b skipBurst) valid() bool {
	return b == (skipBurst{}) ||
		(b.Binding != (bindingID{}) && b.ChangeMs > 0 && (b.UntilMs == 0 || b.UntilMs >= b.ChangeMs))
}

func applySkipBurst(cur Intent, next *Intent, binding bindingID, received int64) {
	if cur.Epoch == next.Epoch && cur.Seq == next.Seq {
		return
	}
	next.Burst = skipBurst{}
	if cur.Epoch != next.Epoch || cur.Report.Player != next.Report.Player || received <= 0 {
		return
	}
	if !next.Playing {
		if next.Report.State == "stopped" && next.StopUntilMs > received && cur.Burst.Binding == binding {
			next.Burst = cur.Burst
		}
		return
	}
	if !cur.PlayingAt(received) && (cur.Report.State != "stopped" || cur.StopUntilMs <= received) {
		return
	}
	prior := cur.Burst
	if prior.Binding != binding {
		prior = skipBurst{}
	}
	if cur.Report.TrackID == next.Report.TrackID {
		next.Burst = prior
		return
	}
	next.Burst = skipBurst{Binding: binding, ChangeMs: received}
	if prior.ChangeMs > 0 && received >= prior.ChangeMs && received-prior.ChangeMs < skipQuietMs {
		next.Burst.UntilMs = addMs(received, skipQuietMs)
	}
}
