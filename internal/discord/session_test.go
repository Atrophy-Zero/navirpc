package discord

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"atrophy/navirpc/internal/auth"
	"atrophy/navirpc/internal/presence"
)

type fakeDoer struct {
	resp  Response
	err   error
	got   Request
	calls int
}

func (f *fakeDoer) Do(r Request) (Response, error) {
	f.got = r
	f.calls++
	return f.resp, f.err
}

func creds() presence.Creds { return presence.Creds{Access: "at", ClientID: "app1"} }

func TestPublish_CreateOmitsSessionToken(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 200, Body: []byte(`{"token":"sess1"}`)}}
	got, err := Publisher{D: f}.Publish("noah", presence.Desired{}, "", creds())
	if err != nil || got != "sess1" || strings.Contains(string(f.got.Body), `"token"`) {
		t.Fatalf("create adopts, sends no token: got=%q err=%v body=%s", got, err, f.got.Body)
	}
}

func TestPublish_UpdateCarriesSessionToken(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 200, Body: []byte(`{"token":"sess2"}`)}}
	got, _ := Publisher{D: f}.Publish("noah", presence.Desired{}, "sess1", creds())
	var sent map[string]any
	if err := json.Unmarshal(f.got.Body, &sent); err != nil {
		t.Fatalf("request body unparseable: %v", err)
	}
	if sent["token"] != "sess1" || got != "sess2" {
		t.Fatalf("update carries held, adopts returned: sent=%v got=%q", sent["token"], got)
	}
}

func TestPublish_UpdateKeepsTokenWhenBodyOmitsIt(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 200, Body: []byte(`{}`)}}
	got, err := Publisher{D: f}.Publish("noah", presence.Desired{}, "sess1", creds())
	if err != nil || got != "sess1" {
		t.Fatalf("tokenless body keeps held: got=%q err=%v", got, err)
	}
}

func TestPublish_RateLimitCarriesRetryAfter(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 429, Headers: map[string]string{"retry-after": "3.5"}}}
	_, err := Publisher{D: f}.Publish("noah", presence.Desired{}, "", creds())
	wire, ok := errors.AsType[*presence.SessionError](err)
	if !ok || wire.Op != "create" || wire.Status != 429 || wire.Kind != presence.Throttled || wire.RetryAfterMs() != 3500 {
		t.Fatalf("429 surfaces the window: %v", err)
	}
}

func TestPublish_RateLimitTakesLongestDelay(t *testing.T) {
	for _, tt := range []struct {
		body   string
		retry  string
		reset  string
		wantMs int64
	}{
		{`{"retry_after":0.0711}`, "", "", 72},
		{`{"retry_after":3.001}`, "2", "1.003", 3001},
		{`{"retry_after":0.1}`, "3", "4.25", 4250},
		{`{"retry_after":"private-value"}`, "NaN", "-1", 2000},
		{`{"retry_after":1e40}`, "3", "4", math.MaxInt64},
	} {
		f := &fakeDoer{resp: Response{StatusCode: 429, Body: []byte(tt.body), Headers: map[string]string{
			"rEtRy-AfTeR": tt.retry, "X-RateLimit-Reset-After": tt.reset,
		}}}
		err := (Publisher{D: f}).Clear("u", "held", creds())
		wire, ok := errors.AsType[*presence.SessionError](err)
		if !ok || wire.Kind != presence.Throttled || wire.RetryAfterMs() != tt.wantMs {
			t.Fatalf("429 delay: expected=%d response=%+v", tt.wantMs, wire)
		}
	}
}

func TestPublish_ClassifiesCreateFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		err    error
		kind   presence.SessionFailure
		code   int
	}{
		{name: "timeout", err: errors.New("private-value"), kind: presence.Uncertain},
		{name: "server error", status: 500, kind: presence.Uncertain},
		{name: "missing handle", status: 200, body: `{}`, kind: presence.Uncertain},
		{name: "invalid reply", status: 200, body: `not json`, kind: presence.Uncertain},
		{name: "bearer denied", status: 401, kind: presence.BearerRejected},
		{name: "forbidden", status: 403, body: `{"code":50001}`, kind: presence.Unclassified, code: 50001},
		{name: "generic invalid form", status: 400, body: `{"code":50035,"errors":{"activities":"invalid"}}`, kind: presence.Unclassified, code: 50035},
		{name: "broken envelope", status: 400, body: `{"code":50035} garbage`, kind: presence.Unclassified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDoer{resp: Response{StatusCode: tc.status, Body: []byte(tc.body)}, err: tc.err}
			handle, err := Publisher{D: f}.Publish("noah", presence.Desired{}, "", creds())
			wire, ok := errors.AsType[*presence.SessionError](err)
			if !ok || wire.Op != "create" || wire.Kind != tc.kind || wire.Status != tc.status || wire.Code != tc.code {
				t.Fatalf("create classification: %v", err)
			}
			if handle != "" || f.calls != 1 || errors.Is(err, auth.ErrInvalidGrant) || strings.Contains(err.Error(), "private-value") {
				t.Fatalf("failed create returned a handle, retried or exposed details: calls=%d err=%v", f.calls, err)
			}
		})
	}
}

func TestPublish_NoAccessTokenErrors(t *testing.T) {
	f := &fakeDoer{}
	_, err := Publisher{D: f}.Publish("noah", presence.Desired{}, "", presence.Creds{ClientID: "app1"})
	wire, ok := errors.AsType[*presence.SessionError](err)
	if !ok || wire.Op != "create" || wire.Kind != presence.NotSent || wire.Status != 0 || f.calls != 0 {
		t.Fatalf("missing bearer: calls=%d err=%v", f.calls, err)
	}
}

func TestClear_NoSessionIsNoop(t *testing.T) {
	f := &fakeDoer{}
	err := Publisher{D: f}.Clear("noah", "", creds())
	if err != nil || f.got.URL != "" {
		t.Fatalf("no session, no call: err=%v url=%q", err, f.got.URL)
	}
}

func TestClear_Succeeds(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 204}}
	if err := (Publisher{D: f}).Clear("noah", "sess1", creds()); err != nil {
		t.Fatalf("204 clears: %v", err)
	}
}

func TestClear_RateLimitSurfaces(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 429, Headers: map[string]string{"retry-after": "2"}}}
	ps, err := presence.Reconcile("u", presence.Desired{Seq: 2, Kind: "clear"},
		presence.PubState{PublishedSeq: 1, SessionToken: "held"}, Publisher{D: f}, creds(), 1000)
	wire, ok := errors.AsType[*presence.SessionError](err)
	if !ok || wire.Op != "delete" || wire.Kind != presence.Throttled || ps.RateLimitedUntil != 3000 {
		t.Fatalf("clear rate window: until=%d err=%v", ps.RateLimitedUntil, err)
	}
}

func TestClear_HeldSessionNeedsBearer(t *testing.T) {
	f := &fakeDoer{}
	err := Publisher{D: f}.Clear("noah", "held", presence.Creds{Access: " \t"})
	wire, ok := errors.AsType[*presence.SessionError](err)
	if !ok || wire.Op != "delete" || wire.Kind != presence.NotSent || wire.Status != 0 || f.calls != 0 {
		t.Fatalf("delete without a bearer: calls=%d err=%v", f.calls, err)
	}
}

func TestClear_Unrecognized400KeepsSession(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 400, Body: []byte(`{"code":50014,"message":"private-value"}`)}}
	ps, err := presence.Reconcile("u", presence.Desired{Seq: 2, Kind: "clear"},
		presence.PubState{PublishedSeq: 1, SessionToken: "held"}, Publisher{D: f}, creds(), 1000)
	wire, ok := errors.AsType[*presence.SessionError](err)
	if !ok || wire.Op != "delete" || wire.Kind != presence.Unclassified || wire.Status != 400 || wire.Code != 50014 {
		t.Fatalf("unrecognized delete response: %v", err)
	}
	if ps.SessionToken != "held" || ps.PublishedSeq != 1 || strings.Contains(err.Error(), "private-value") {
		t.Fatal("failed clear dropped state or exposed response")
	}
}

func TestPublish_RejectedCardKeepsSession(t *testing.T) {
	body := `{"code":50035,"errors":{"activities":{"0":{"name":{"_errors":[{"code":"BASE_TYPE_REQUIRED","message":"private-value"}]}}}}}`
	f := &fakeDoer{resp: Response{StatusCode: 400, Body: []byte(body)}}
	ps, err := presence.Reconcile("u", presence.Desired{Seq: 2, Kind: "play"},
		presence.PubState{PublishedSeq: 1, SessionToken: "held"}, Publisher{D: f}, creds(), 1000)
	wire, ok := errors.AsType[*presence.SessionError](err)
	if !ok || wire.Op != "update" || wire.Kind != presence.CardRejected || wire.Status != 400 || wire.Code != 50035 {
		t.Fatalf("rejected activity classification: %v", err)
	}
	if ps.SessionToken != "held" || ps.PublishedSeq != 1 || f.calls != 1 ||
		!strings.Contains(string(f.got.Body), `"token":"held"`) || strings.Contains(err.Error(), "private-value") {
		t.Fatal("rejected update dropped state, tried another request or exposed response")
	}
}

func TestPublish_UpdateSurvivesGarbageBody(t *testing.T) {
	f := &fakeDoer{resp: Response{StatusCode: 200, Body: []byte(`not json`)}}
	got, err := Publisher{D: f}.Publish("noah", presence.Desired{}, "sess1", creds())
	if err != nil || got != "sess1" {
		t.Fatalf("held token survives a garbage update body: got=%q err=%v", got, err)
	}
}
