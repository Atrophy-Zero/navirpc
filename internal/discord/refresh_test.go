package discord

import (
	"errors"
	"strings"
	"testing"

	"atrophy/navirpc/internal/auth"
)

func TestRefresh_ParsesGrant(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 200, Body: []byte(`{"access_token":"at2","refresh_token":"rt2","expires_in":604800}`)}}
	access, refresh, exp, err := Refresher{D: f}.Refresh("app1", "rt1")
	if err != nil || access != "at2" || refresh != "rt2" || exp != 604800 {
		t.Fatalf("grant parsed whole: access=%q refresh=%q exp=%d err=%v", access, refresh, exp, err)
	}
}

func TestDecodeGrant_BadLifetimeKeepsRotation(t *testing.T) {
	access, refresh, exp, err := decodeGrant([]byte(`{"refresh_token":"r2","access_token":"at","expires_in":"bad"}`))
	if err == nil || access != "" || refresh != "r2" || exp != 0 {
		t.Fatalf("bad bearer lost a valid rotation or escaped decode: err=%v", err)
	}
}

func TestDecodeGrant_BlankBearerKeepsRotation(t *testing.T) {
	access, refresh, exp, err := decodeGrant([]byte(`{"refresh_token":"r2","access_token":" \t","expires_in":7200}`))
	if err == nil || access != "" || refresh != "r2" || exp != 0 {
		t.Fatalf("blank bearer lost a rotation or escaped decode: %v", err)
	}
}

func TestDecodeGrant_RotationIsOptional(t *testing.T) {
	access, refresh, exp, err := decodeGrant([]byte(`{"access_token":"at.+/_-=","expires_in":604800}`))
	if err != nil || access != "at.+/_-=" || refresh != "" || exp != 604800 {
		t.Fatalf("valid bearer without rotation: err=%v", err)
	}
}

func TestDecodeGrant_MalformedRotationRejectsBearer(t *testing.T) {
	access, refresh, exp, err := decodeGrant([]byte(`{"refresh_token":null,"access_token":"at","expires_in":604800}`))
	if err == nil || access != "" || refresh != "" || exp != 0 {
		t.Fatalf("malformed rotation was ignored: err=%v", err)
	}
}

func TestRefresh_429RefusesRenewal(t *testing.T) {
	for _, tc := range []struct {
		name, header, body string
		wait               int64
	}{
		{"body longer", "3", `{"retry_after":12.5}`, 12_500},
		{"header longer", "6", `{"retry_after":4}`, 6_000},
		{"unparseable", "", `{"retry_after":`, 2_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDoer{resp: Response{StatusCode: 429, Headers: map[string]string{"Retry-After": tc.header}, Body: []byte(tc.body)}}
			access, refresh, exp, err := Refresher{D: f}.Refresh("app1", "rt1")
			refusal, ok := errors.AsType[*auth.RenewalRefusal](err)
			if !errors.Is(err, auth.ErrRenewalRefused) || !ok || refusal.WaitMs != tc.wait ||
				access != "" || refresh != "" || exp != 0 {
				t.Fatalf("token endpoint refusal: hint=%+v err=%v", refusal, err)
			}
		})
	}
}

func TestRefresh_InvalidGrantOn400(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 400, Body: []byte(`{"error":"invalid_grant"}`)}}
	_, _, _, err := Refresher{D: f}.Refresh("app1", "rt1")
	if !errors.Is(err, auth.ErrInvalidGrant) || errors.Is(err, auth.ErrRenewalRefused) {
		t.Fatalf("400 is the dead-token sentinel: %v", err)
	}
}

func TestRefresh_ServerErrorIsTransient(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 502, Body: []byte(`{"error":"invalid_grant","refresh_token":"rt2"}`)}}
	_, refresh, _, err := Refresher{D: f}.Refresh("app1", "rt1")
	if err == nil || errors.Is(err, auth.ErrInvalidGrant) || errors.Is(err, auth.ErrRenewalRefused) || refresh != "" {
		t.Fatalf("5xx yielded a grant or a definite verdict: %v", err)
	}
}

func TestRefresh_MalformedBodyErrors(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 200, Body: []byte(`{"access_token":`)}}
	access, _, _, err := Refresher{D: f}.Refresh("app1", "rt1")
	if err == nil || access != "" || errors.Is(err, auth.ErrRenewalRefused) || errors.Is(err, auth.ErrInvalidGrant) {
		t.Fatalf("unparseable 200 is an error: access=%q err=%v", access, err)
	}
}

func TestRefresh_TransportFailureKeepsDetailsPrivate(t *testing.T) {
	f := &fakeDoer{err: errors.New("dial timeout on private-value")}
	_, _, _, err := Refresher{D: f}.Refresh("app1", "rt1")
	if err == nil || errors.Is(err, auth.ErrRenewalRefused) || strings.Contains(err.Error(), "private-value") {
		t.Fatalf("transport failure classification or redaction: %v", err)
	}
}

func TestRefresh_Other400IsTransient(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 400, Body: []byte(`{"error":"invalid_request"}`)}}
	_, _, _, err := Refresher{D: f}.Refresh("app1", "rt1")
	if err == nil || errors.Is(err, auth.ErrInvalidGrant) {
		t.Fatalf("a non-grant 400 must not kill the token: %v", err)
	}
	if strings.Contains(err.Error(), "invalid_request") {
		t.Fatalf("unrecognized error echoed into diagnostics: %v", err)
	}
}

func TestRefresh_Unparseable400IsTransient(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 400, Body: []byte(`cloudflare says no`)}}
	_, _, _, err := Refresher{D: f}.Refresh("app1", "rt1")
	if err == nil || errors.Is(err, auth.ErrInvalidGrant) {
		t.Fatalf("ambiguity must not kill the token: %v", err)
	}
	if strings.Contains(err.Error(), "cloudflare says no") {
		t.Fatalf("raw body leaked into the error: %v", err)
	}
}
