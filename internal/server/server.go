package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"gitea.deepak.science/deepak/taiga/internal/clientip"
	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/filerepo"
	"gitea.deepak.science/deepak/taiga/internal/jobs"
	"gitea.deepak.science/deepak/taiga/internal/metrics"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/oidc"
	"gitea.deepak.science/deepak/taiga/internal/ratelimit"
	"gitea.deepak.science/deepak/taiga/internal/routes"
	"gitea.deepak.science/deepak/taiga/internal/sources"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/weather"
)

// Server represents the HTTP server
type Server struct {
	config *config.Config
	model  models.Model
	server *http.Server
	// metrics serves GET /metrics on its own port; nil when app.metrics_port is unset.
	metrics *http.Server
	worker  *jobs.Worker

	mu         sync.Mutex
	stopWorker func()
}

// Option adjusts what New builds.
type Option func(*serverOptions)

type serverOptions struct {
	build routes.Build
}

// WithBuild names what the binary was built from, for the admin's deployment page.
func WithBuild(b routes.Build) Option {
	return func(o *serverOptions) { o.build = b }
}

// New creates a new server instance
func New(cfg *config.Config, opts ...Option) (*Server, error) {
	var so serverOptions
	for _, opt := range opts {
		opt(&so)
	}
	registrationOpen, err := cfg.RegistrationOpen()
	if err != nil {
		return nil, err
	}
	log.Printf("Registration open: %v", registrationOpen)

	// Initialize store
	m, err := models.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize store: %w", err)
	}

	// create toker
	toker, err := tokens.New(*cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize toker: %w", err)
	}

	// create filerepo
	fileRepo, err := filerepo.NewFileRepo(*cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize filerepo: %w", err)
	}
	backend := cfg.FileRepo.Type
	if backend == "" {
		backend = "local"
	}
	fileRepo = metrics.FileRepo(fileRepo, backend)

	// The flow cookie's key comes from the token signing key, so it survives restarts and is shared by replicas without another secret to manage.
	privateKey, err := os.ReadFile(cfg.Tokens.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("reading the token signing key: %w", err)
	}
	flowKey := sha256.Sum256(append([]byte("taiga oidc flow\x00"), privateKey...))
	discoverCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	providers, err := oidc.New(discoverCtx, cfg.Auth, flowKey[:])
	if err != nil {
		return nil, err
	}
	log.Printf("Password login: %v; OIDC providers: %d", cfg.Auth.PasswordLogin, len(providers.Providers()))

	// The same key seals what sources store, for the same reason: a connection outlives a restart, and rotating the key means connecting again.
	var sourceManager *sources.Manager
	if cfg.Sources.Coros.Enabled {
		sourceManager, err = sources.New(m, cfg.Sources.Coros.Endpoint, cfg.Auth.PublicBaseURL, cfg.Auth.APIBase(), privateKey)
		if err != nil {
			return nil, err
		}
		log.Printf("Sources: COROS")
	}

	// Create routes handler
	routesHandler := routes.New(m, toker, fileRepo,
		routes.WithRegistration(registrationOpen),
		routes.WithPasswordLogin(cfg.Auth.PasswordLogin),
		routes.WithMaxUploadBytes(cfg.App.MaxUploadBytes),
		routes.WithOIDC(providers),
		routes.WithSources(sourceManager),
		routes.WithSignInLimits(signInLimits(cfg.Auth.RateLimits)),
		routes.WithAdmins(models.NewAdmins(cfg.Auth.Admins)),
		routes.WithDeployment(routes.Deployment{Build: so.build, Weather: cfg.Weather.Provider, Metrics: cfg.App.MetricsPort != ""}),
	)

	clientIPs, err := clientip.New(cfg.App.TrustedProxies)
	if err != nil {
		return nil, err
	}
	log.Printf("Trusted proxies: %v", cfg.App.TrustedProxies)

	// Create chi router for middleware
	r := chi.NewRouter()

	// Setup router with middleware

	// Add middleware
	// First, so the log line and every handler has the client IP (clientip.FromRequest).
	r.Use(clientIPs.Middleware)
	r.Use(requestLogger)
	// Outside Recoverer, so a panic counts as the 500 it becomes.
	r.Use(metrics.Middleware)
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)
	// An export or an import streams for as long as the files take, so it keeps its own deadlines instead.
	r.Use(middleware.Maybe(middleware.Timeout(30*time.Second), func(r *http.Request) bool { return r.URL.Path != "/export" && r.URL.Path != "/import" }))

	// CORS for development
	if cfg.App.IsDevelopment() {
		// An import is a tar as the raw body.
		r.Use(middleware.AllowContentType("application/json", "multipart/form-data", "application/x-tar"))
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Accept, Authorization, Content-Type, X-CSRF-Token")

				if r.Method == "OPTIONS" {
					w.WriteHeader(http.StatusOK)
					return
				}

				next.ServeHTTP(w, r)
			})
		})
	}

	// Mount the routes handler
	r.Mount("/", routesHandler)

	// Create HTTP server
	server := &http.Server{
		Addr:         ":" + cfg.App.Port,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	worker := jobs.NewWorker(m, fileRepo)
	worker.Sources = sourceManager
	switch cfg.Weather.Provider {
	case "":
	case "open-meteo":
		worker.Weather = weather.NewOpenMeteo(cfg.Weather.BaseURL)
		log.Printf("Weather: open-meteo")
	default:
		return nil, fmt.Errorf("weather.provider must be \"open-meteo\" or empty, got %q", cfg.Weather.Provider)
	}

	// On a port of its own, so the frontend's /api proxy never reaches it and it needs no sign-in.
	var metricsServer *http.Server
	if cfg.App.MetricsPort != "" {
		metrics.SetState(m)
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", metrics.Handler())
		metricsServer = &http.Server{
			Addr:              ":" + cfg.App.MetricsPort,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      15 * time.Second,
		}
		log.Printf("Metrics on port %s", cfg.App.MetricsPort)
	}

	return &Server{
		config:  cfg,
		model:   m,
		server:  server,
		metrics: metricsServer,
		worker:  worker,
	}, nil
}

// MetricsHandler is what the metrics port serves, nil when it's off.
func (s *Server) MetricsHandler() http.Handler {
	if s.metrics == nil {
		return nil
	}
	return s.metrics.Handler
}

// Handler is what the API port serves.
func (s *Server) Handler() http.Handler { return s.server.Handler }

// Start runs the job worker and serves HTTP until Shutdown.
func (s *Server) Start() error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.mu.Lock()
	s.stopWorker = func() { cancel(); <-done }
	s.mu.Unlock()
	go func() {
		defer close(done)
		s.worker.Run(ctx)
	}()
	if s.metrics != nil {
		go func() {
			// Metrics going dark is no reason to stop serving the API.
			if err := s.metrics.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				log.Printf("metrics server: %v", err)
			}
		}()
	}

	err := s.server.ListenAndServe()
	if !errors.Is(err, http.ErrServerClosed) {
		s.haltWorker()
	}
	return err
}

func (s *Server) haltWorker() {
	s.mu.Lock()
	stop := s.stopWorker
	s.stopWorker = nil
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// Shutdown stops taking requests, lets the current job finish, then closes the store.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.server.Shutdown(ctx)
	if s.metrics != nil {
		if mErr := s.metrics.Shutdown(ctx); mErr != nil {
			log.Printf("Error shutting down metrics server: %v", mErr)
		}
	}
	s.haltWorker()
	if s.model != nil {
		if err := s.model.Close(); err != nil {
			log.Printf("Error closing model: %v", err)
		}
	}
	return err
}

// signInLimits makes auth.rate_limits' buckets, each named as its config key; none when they're turned off.
func signInLimits(c config.RateLimitsConfig) routes.SignInLimits {
	if !c.Enabled {
		log.Printf("Sign-in rate limits: off")
		return routes.SignInLimits{}
	}
	limiters := map[string]*ratelimit.Limiter{}
	for name, l := range c.Limits() {
		limiters[name] = ratelimit.New(name, ratelimit.Limit{Burst: l.Burst, Every: l.Every}, c.MaxKeys)
	}
	log.Printf("Sign-in rate limits: on, at most %d keys each", c.MaxKeys)
	return routes.SignInLimits{
		LoginIP:     limiters["login_ip"],
		LoginEmail:  limiters["login_email"],
		Device:      limiters["device"],
		DeviceToken: limiters["device_token"],
		Refresh:     limiters["refresh"],
		OIDCLogin:   limiters["oidc_login"],
	}
}
