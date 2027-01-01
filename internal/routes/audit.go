package routes

import (
	"net/http"

	"gitea.deepak.science/deepak/taiga/internal/audit"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
)

// audited writes one audit line of the event for each request, naming the signed-in user unless the handler named someone (audit.Note); docs/admin.md, "The audit trail".
func audited(event string) func(http.Handler) http.Handler {
	return audit.Middleware(event, func(r *http.Request, e *audit.Event) {
		if e.UserID != 0 {
			return
		}
		if userToken, err := tokens.UserTokenFromContext(r.Context()); err == nil {
			e.UserID = userToken.ID
		}
	})
}

// auditAs renames the audit line a request under audited writes, for a call worth its own name, such as an admin disabling an account.
func auditAs(event string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			audit.Note(r.Context(), func(e *audit.Event) { e.Event = event })
			next.ServeHTTP(w, r)
		})
	}
}
