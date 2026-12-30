package audit_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/audit"
)

// serve sends one request through Recoverer, as the server mounts it, and Middleware around h, and gives the status the client saw and the line written.
func serve(t *testing.T, h http.HandlerFunc) (int, audit.Event) {
	t.Helper()
	var lines []string
	t.Cleanup(audit.SetSink(func(line string) { lines = append(lines, line) }))
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.With(audit.Middleware("admin", nil)).Post("/admin/reprocess", h)
	rec := httptest.NewRecorder()
	// Recoverer re-panics http.ErrAbortHandler for net/http to cut the connection; a recorder has no connection, so catch it here.
	func() {
		defer func() {
			if p := recover(); p != nil && p != http.ErrAbortHandler {
				panic(p)
			}
		}()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/admin/reprocess", nil))
	}()
	require.Len(t, lines, 1)
	body, ok := strings.CutPrefix(lines[0], "audit: ")
	require.True(t, ok, lines[0])
	var e audit.Event
	require.NoError(t, json.Unmarshal([]byte(body), &e))
	return rec.Code, e
}

func TestMiddlewareOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		h       http.HandlerFunc
		status  int
		outcome string
	}{
		{"ok", func(w http.ResponseWriter, r *http.Request) {}, http.StatusOK, audit.Success},
		{"created", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusCreated) }, http.StatusCreated, audit.Success},
		{"forbidden", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }, http.StatusForbidden, audit.Denied},
		{"conflict", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusConflict) }, http.StatusConflict, audit.Failure},
		{"server error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }, http.StatusBadGateway, audit.Error},
		{"noted", func(w http.ResponseWriter, r *http.Request) {
			audit.Note(r.Context(), func(e *audit.Event) { e.Outcome = audit.Denied })
			w.WriteHeader(http.StatusNotFound)
		}, http.StatusNotFound, audit.Denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, e := serve(t, tc.h)
			assert.Equal(t, tc.status, status)
			assert.Equal(t, tc.status, e.Status)
			assert.Equal(t, tc.outcome, e.Outcome)
			assert.Equal(t, "/admin/reprocess", e.Route)
		})
	}
}

func TestPanickingHandlerIsAnError(t *testing.T) {
	status, e := serve(t, func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	assert.Equal(t, http.StatusInternalServerError, status, "the Recoverer still answers")
	assert.Equal(t, audit.Error, e.Outcome)
	assert.Equal(t, http.StatusInternalServerError, e.Status)
}

func TestPanicAfterTheStatusWentOutIsAnError(t *testing.T) {
	// An export: the 200 is sent, then the tar fails partway and the handler cuts the connection.
	_, e := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		panic(http.ErrAbortHandler)
	})
	assert.Equal(t, audit.Error, e.Outcome)
	assert.Equal(t, http.StatusOK, e.Status, "the status the client was sent")
}
