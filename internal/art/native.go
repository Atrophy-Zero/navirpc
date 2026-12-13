package art

const NativeProvider = "navidrome"

type NativeCover uint8

const (
	CoverUnknown NativeCover = iota
	CoverAbsent
	CoverPresent
)

type NativeReference struct {
	URL   string
	Cover NativeCover
}

type Native struct {
	Allowed bool
	Read    func(user, trackID string) (NativeReference, error)
}

func (p Native) Slot(m Meta, current CatalogEvidence) CatalogSlot {
	if !p.Allowed || p.Read == nil || m.TrackID == "" {
		return CatalogSlot{}
	}
	return CatalogSlot{native: catalogKey(NativeProvider, []string{m.TrackID}), Current: current}
}

func (p Native) Lookup(user string, m Meta, previous CatalogEvidence, nowMs func() int64) CatalogEvidence {
	slot := p.Slot(m, previous)
	result := p.Resolve(user, m)
	return evidence(slot.Key(), result, previous, nowMs())
}

func (p Native) Resolve(user string, m Meta) Result {
	if !p.Allowed || p.Read == nil || m.TrackID == "" || user == "" {
		return Result{State: Unavailable}
	}
	ref, err := p.Read(user, m.TrackID)
	if err != nil {
		return Result{State: Temporary}
	}
	switch {
	case ref.Cover == CoverAbsent:
		return Result{State: Miss}
	case ref.Cover == CoverPresent && httpsImage(ref.URL):
		return Result{State: Hit, URL: ref.URL}
	default:
		return Result{State: Temporary}
	}
}
