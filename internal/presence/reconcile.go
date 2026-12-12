package presence

import "fmt"

const keepaliveMs = 15 * 60 * 1000

// discord's headless-session bucket is 5 requests / 20s. stay a step under it and coalesce
// the rest, so somebody scrub-spamming through a track never trips a 429
const (
	rateWindowMs = 20000
	rateMax      = 4
	rateBucket   = 5 // discord's actual limit, clears may spend the last slot publishes wont
)

type SessionFailure string

const (
	NotSent        SessionFailure = "not sent"
	Throttled      SessionFailure = "rate limited"
	BearerRejected SessionFailure = "bearer rejected"
	CardRejected   SessionFailure = "card rejected"
	Unclassified   SessionFailure = "unclassified response"
	Uncertain      SessionFailure = "outcome unknown"
)

type SessionError struct {
	Op           string
	Kind         SessionFailure
	Status, Code int
	WaitMs       int64
}

func (e *SessionError) Error() string {
	return fmt.Sprintf("session %s: %s (http %d, code %d)", e.Op, e.Kind, e.Status, e.Code)
}

func (e *SessionError) RetryAfterMs() int64 { return e.WaitMs }

// the caller proves it ran the refresh by handing the creds over, the publisher
// never reaches into storage for them
type Creds struct {
	Access   string
	ClientID string
}

type Publisher interface {
	Publish(userID string, d Desired, sessionToken string, c Creds) (newSessionToken string, err error)
	Clear(userID, sessionToken string, c Creds) error
}

type Desired struct {
	Seq  int64
	Kind string
	Act  Activity
}

func recentTimes(times []int64, cutoff int64) []int64 {
	var out []int64
	for _, t := range times {
		if t >= cutoff {
			out = append(out, t)
		}
	}
	return out
}

func backoffMs(fails int) int64 {
	const base, maxMs = 5000, 300000
	d := int64(base) << (fails - 1)
	if d <= 0 || d > maxMs {
		return maxMs
	}
	return d
}
