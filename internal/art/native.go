package art

const NativeProvider = "navidrome"

type NativeCover uint8

const (
	CoverUnknown NativeCover = iota
	CoverAbsent
	CoverPresent
)

type NativeReference struct {
	URL       string
	Cover     NativeCover
	Reachable bool
}

type Native struct {
	Allowed bool
	Sign    func(trackID string) (NativeReference, error)
}

func (p Native) Slot(m Meta, current CatalogEvidence) CatalogSlot {
	if !p.Allowed || p.Sign == nil || m.TrackID == "" {
		return CatalogSlot{}
	}
	return CatalogSlot{native: catalogKey(NativeProvider, []string{m.TrackID}), Current: current}
}

func (p Native) Lookup(m Meta, previous CatalogEvidence, nowMs func() int64) CatalogEvidence {
	result := p.Resolve(m)
	return evidence(catalogKey(NativeProvider, []string{m.TrackID}), result, previous, nowMs())
}

func (p Native) Resolve(m Meta) Result {
	if !p.Allowed || p.Sign == nil || m.TrackID == "" {
		return Result{State: Unavailable}
	}
	ref, err := p.Sign(m.TrackID)
	if err != nil {
		return Result{State: Temporary}
	}
	switch {
	case ref.Cover == CoverAbsent:
		return Result{State: Miss}
	case ref.Cover == CoverPresent && ref.Reachable && httpsImage(ref.URL):
		return Result{State: Hit, URL: ref.URL}
	default:
		return Result{State: Temporary}
	}
}
