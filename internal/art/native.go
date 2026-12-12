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

func (p Native) Resolve(m Meta, _ Fetch) Result {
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
