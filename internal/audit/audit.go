// Package audit writes the audit trail: one `audit: {...}` JSON line for each sign-in, session, identity, export, import and admin call (docs/admin.md, "The audit trail").
// A line carries ids, the route pattern, the client IP and an outcome, and nothing else: an Event has no field an email, a token, a claim, a URL or a query could go in.
package audit

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5/middleware"

	"gitea.deepak.science/deepak/taiga/internal/clientip"
	"gitea.deepak.science/deepak/taiga/internal/metrics"
)

// Outcomes: what came of the attempt.
const (
	// Success: it was done.
	Success = "success"
	// Failure: the request was wrong: bad credentials, a spent grant, an archive that won't read.
	Failure = "failure"
	// Denied: the caller isn't allowed, such as a disabled account signing in or a non-admin under /admin.
	Denied = "denied"
	// Error: the server failed.
	Error = "error"
)

// Sign-in methods, the method label of taiga_auth_attempts_total.
const (
	Password = "password"
	OIDC     = "oidc"
	Device   = "device"
	Refresh  = "refresh"
)

// Event is one audit line. Each field is an id, a configured name or one of a fixed handful of values, never what a client sent.
type Event struct {
	// What happened: sign_in, register, session_create, session_revoke, sign_out, device_approve, device_deny, identity_link, identity_unlink, export, import, admin, account_create, account_disable, account_enable, sessions_end.
	Event string `json:"event"`
	// For a sign-in, how: password, oidc, device or refresh.
	Method string `json:"method,omitempty"`
	// The configured OIDC provider's name, for a sign-in or link through one.
	Provider string `json:"provider,omitempty"`
	Outcome  string `json:"outcome"`
	// The account acting, or signing in; left out when it isn't known, as for a wrong password.
	UserID int32 `json:"user_id,omitempty"`
	// The account an admin call acted on.
	TargetUserID int32 `json:"target_user_id,omitempty"`
	// The session made or ended.
	SessionID  int32  `json:"session_id,omitempty"`
	HTTPMethod string `json:"http_method"`
	// chi's route pattern, never the path or its query.
	Route  string `json:"route"`
	Status int    `json:"status,omitempty"`
	// clientip.FromRequest's.
	ClientIP string `json:"client_ip"`
}

var (
	sinkMu sync.RWMutex
	sink   = func(line string) { log.Print(line) }
)

// SetSink sends each line (`audit: {...}`) to f in place of the log, until the returned func puts the previous one back; for tests.
func SetSink(f func(line string)) (restore func()) {
	sinkMu.Lock()
	prev := sink
	sink = f
	sinkMu.Unlock()
	return func() {
		sinkMu.Lock()
		sink = prev
		sinkMu.Unlock()
	}
}

// Log writes e, filling in the request's method, route pattern and client IP.
// Call it from a handler, or after one has run: the route pattern is only whole once every router has matched.
func Log(r *http.Request, e Event) {
	e.HTTPMethod = r.Method
	e.Route = metrics.Route(r)
	e.ClientIP = clientip.FromRequest(r)
	b, err := json.Marshal(e)
	if err != nil {
		log.Printf("audit: encoding %s: %v", e.Event, err)
		return
	}
	sinkMu.RLock()
	f := sink
	sinkMu.RUnlock()
	f("audit: " + string(b))
}

// SignIn logs a sign-in attempt and counts it in taiga_auth_attempts_total{method,outcome}.
func SignIn(r *http.Request, method, provider, outcome string, userID int32) {
	metrics.AuthAttempt(method, outcome)
	Log(r, Event{Event: "sign_in", Method: method, Provider: provider, Outcome: outcome, UserID: userID})
}

type ctxKey struct{}

// Note lets a handler under Middleware add to the line it will write: an id, a more specific event name, or an outcome the status wouldn't give.
// Outside Middleware it does nothing.
func Note(ctx context.Context, f func(*Event)) {
	if e, ok := ctx.Value(ctxKey{}).(*Event); ok {
		f(e)
	}
}

// Middleware writes one line of the event for every request it serves, after the handler is done, with the status it answered; a handler that panics is an error, with a 500 unless a status already went out.
// The outcome is the handler's, through Note, or else read from the status (OutcomeOf); finish fills in what only the caller can read from the request, such as the signed-in user.
func Middleware(event string, finish func(*http.Request, *Event)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			e := &Event{Event: event}
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, e))
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			// Cleared once the handler returns; still set in the deferred func means it's panicking. Nothing recovers here, so the panic goes on to the server's Recoverer with its own stack.
			panicked := true
			defer func() {
				e.Status = ww.Status()
				if panicked {
					// The client gets a 500 from the Recoverer, or, after a status already went out (an export's http.ErrAbortHandler), a cut connection: either way the call failed.
					if e.Status == 0 {
						e.Status = http.StatusInternalServerError
					}
					e.Outcome = Error
				}
				if e.Status == 0 {
					e.Status = http.StatusOK
				}
				if e.Outcome == "" {
					e.Outcome = OutcomeOf(e.Status)
				}
				if finish != nil {
					finish(r, e)
				}
				Log(r, *e)
			}()
			next.ServeHTTP(ww, r)
			panicked = false
		})
	}
}

// OutcomeOf reads an outcome from a status: a 401 or 403 is denied, another 4xx a failure, a 5xx an error.
func OutcomeOf(status int) string {
	switch {
	case status >= 500:
		return Error
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return Denied
	case status >= 400:
		return Failure
	}
	return Success
}
