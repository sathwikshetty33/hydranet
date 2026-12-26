package deception

import (
	"encoding/json"
	"log"
	"sync"
	"time"
)

const (
	maxExchanges   = 50  // kept per session; the rest is only counted
	maxLoggedBytes = 200 // per request
)

// Outcomes of a session.
const (
	OutcomeCompleted          = "completed"
	OutcomeBadMetadata        = "bad_metadata"
	OutcomeUnknownDestination = "unknown_destination"
	OutcomeOverLimit          = "over_limit"
	OutcomeTimeout            = "timeout"
	OutcomeHandlerError       = "handler_error"
	OutcomeHandlerPanic       = "handler_panic"
)

// Exchange is one request of the client and how it was answered.
type Exchange struct {
	Request string `json:"request"`
	Outcome string `json:"outcome"`
}

// SessionRecord is what the engine reports about one connection.
type SessionRecord struct {
	Time        time.Time  `json:"time"`
	Pod         string     `json:"pod,omitempty"` // namespace/name of the source
	Source      string     `json:"source"`
	Destination string     `json:"destination,omitempty"`
	Profile     string     `json:"profile,omitempty"`
	Protocol    string     `json:"protocol,omitempty"`
	Outcome     string     `json:"outcome"`
	Error       string     `json:"error,omitempty"`
	DurationMS  int64      `json:"duration_ms"`
	Requests    int        `json:"requests"`
	Exchanges   []Exchange `json:"exchanges,omitempty"`

	mu sync.Mutex
}

func (r *SessionRecord) observe(request, outcome string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Requests++
	if len(r.Exchanges) < maxExchanges {
		r.Exchanges = append(r.Exchanges, Exchange{clip(request), clip(outcome)})
	}
}

func clip(s string) string {
	if len(s) > maxLoggedBytes {
		return s[:maxLoggedBytes] + "..."
	}
	return s
}

// LogSession writes a record as one line of JSON, which also escapes control characters.
func LogSession(r *SessionRecord) {
	line, err := json.Marshal(r)
	if err != nil {
		log.Printf("deception: encode session record: %v", err)
		return
	}
	log.Printf("deception: %s", line)
}
