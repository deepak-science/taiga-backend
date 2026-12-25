package server

import (
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"gitea.deepak.science/deepak/taiga/internal/metrics"
)

// requestLogger logs each request's method, the route chi matched, its status and how long it took.
// Never the URL: a path carries ids, and a query can carry secrets, such as the OIDC callback's code and state.
func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		start := time.Now()
		defer func() {
			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			log.Printf("%s %s %d %s", r.Method, metrics.Route(r), status, time.Since(start).Round(time.Microsecond))
		}()
		next.ServeHTTP(ww, r)
	})
}
