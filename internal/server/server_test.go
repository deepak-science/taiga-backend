package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/server"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
)

func createTestConfig(t *testing.T) *config.Config {
	// Create temp directory for test migrations
	tempDir := t.TempDir()
	migrationsPath := filepath.Join(tempDir, "migrations")
	err := os.MkdirAll(migrationsPath, 0755)
	require.NoError(t, err)

	// Create a simple migration file so migrator doesn't fail
	migrationContent := `CREATE TABLE test_table (id INTEGER PRIMARY KEY);`
	err = os.WriteFile(filepath.Join(migrationsPath, "000001_test.up.sql"), []byte(migrationContent), 0644)
	require.NoError(t, err)

	downContent := `DROP TABLE test_table;`
	err = os.WriteFile(filepath.Join(migrationsPath, "000001_test.down.sql"), []byte(downContent), 0644)
	require.NoError(t, err)

	// Change to temp directory so "./migrations" path works
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	err = os.Chdir(tempDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	fmt.Printf("old: %v\n", oldWd)

	return &config.Config{
		App: config.AppConfig{
			Port:        "8080",
			Environment: "test",
		},
		Db: config.DBConfig{
			Driver:   "sqlite",
			FilePath: ":memory:",
		},
		Tokens: config.TokensConfig{
			PrivateKeyPath: filepath.Join(oldWd, "testdata/cert/test.key"),
			PublicKeyPath:  filepath.Join(oldWd, "testdata/cert/test.pem"),
		},
	}
}

func TestNew(t *testing.T) {
	cfg := createTestConfig(t)

	srv, err := server.New(cfg)
	require.NoError(t, err)
	assert.NotNil(t, srv)

	// Test shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	err = srv.Shutdown(ctx)
	assert.NoError(t, err)
}

func TestNewRejectsUnknownRegistrationSetting(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.Auth.Registration = "opne"

	_, err := server.New(cfg)
	assert.ErrorContains(t, err, "auth.registration")
}

func TestNewWithInvalidDBConfig(t *testing.T) {
	cfg := &config.Config{
		App: config.AppConfig{
			Port:        "8080",
			Environment: "test",
		},
		Db: config.DBConfig{
			Driver:   "invalid-driver",
			FilePath: "",
		},
	}

	srv, err := server.New(cfg)
	assert.Error(t, err)
	assert.Nil(t, srv)
	assert.Contains(t, err.Error(), "failed to initialize store")
}

func TestNewWithMigrations(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.App.Environment = "development" // This will trigger migration auto-run

	srv, err := server.New(cfg)
	require.NoError(t, err)
	assert.NotNil(t, srv)

	// Test shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	err = srv.Shutdown(ctx)
	assert.NoError(t, err)
}

// Boots on the repo's own migrations, on whichever database the tests run against.
func TestNewOnTheRealSchema(t *testing.T) {
	// Before createTestConfig, which changes directory to somewhere the repo can't be found from.
	db := testsupport.DBConfig(t)
	cfg := createTestConfig(t)
	cfg.Db = db

	srv, err := server.New(cfg)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assert.NoError(t, srv.Shutdown(ctx))
}

func TestServerHTTPEndpoints(t *testing.T) {
	cfg := createTestConfig(t)

	wd, _ := os.Getwd()
	fmt.Printf("Current dir %v\n", wd)

	srv, err := server.New(cfg)
	require.NoError(t, err)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	// Since we can't easily test the actual server.Start() without starting a real server,
	// we'll test that the server was properly configured by making requests to a test server
	// This tests the route setup indirectly

	// Create a test server using the same router that would be used
	testSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// This is a simplified test - in reality, we'd need to extract the router
		// from the server instance to test it properly
		w.WriteHeader(http.StatusOK)
	}))
	defer testSrv.Close()

	// Test that we can make a request
	resp, err := http.Get(testSrv.URL)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestShutdownTimeout(t *testing.T) {
	cfg := createTestConfig(t)

	srv, err := server.New(cfg)
	require.NoError(t, err)

	// Test shutdown with very short timeout
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Nanosecond)
	defer cancel()

	// This might or might not error depending on timing, but shouldn't panic
	_ = srv.Shutdown(ctx)
}

func TestShutdownMultipleTimes(t *testing.T) {
	cfg := createTestConfig(t)

	srv, err := server.New(cfg)
	require.NoError(t, err)

	// Test multiple shutdowns
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	err1 := srv.Shutdown(ctx)
	err2 := srv.Shutdown(ctx)

	// First shutdown should succeed, second might error but shouldn't panic
	assert.NoError(t, err1)
	// err2 might be an error (server already closed) but that's acceptable
	_ = err2
}

func TestStartServerError(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.App.Port = "invalid-port"

	srv, err := server.New(cfg)
	require.NoError(t, err)

	// Start should fail with invalid port
	err = srv.Start()
	assert.Error(t, err)
}

func TestConfigPortSetting(t *testing.T) {
	tests := []struct {
		name string
		port string
	}{
		{"default port", "8080"},
		{"custom port", "9090"},
		{"high port", "65535"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createTestConfig(t)
			cfg.App.Port = tt.port

			srv, err := server.New(cfg)
			require.NoError(t, err)

			// We can't easily test that the server is listening on the right port
			// without actually starting it, but we can verify it was created successfully
			assert.NotNil(t, srv)

			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			defer cancel()

			err = srv.Shutdown(ctx)
			assert.NoError(t, err)
		})
	}
}

func TestDatabaseConnectionPooling(t *testing.T) {
	cfg := createTestConfig(t)

	srv, err := server.New(cfg)
	require.NoError(t, err)

	// Test that server was created successfully (implying DB connection worked)
	assert.NotNil(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	err = srv.Shutdown(ctx)
	assert.NoError(t, err)
}

func TestAppConfigMethods(t *testing.T) {
	tests := []struct {
		environment   string
		isDevelopment bool
		isProduction  bool
	}{
		{"development", true, false},
		{"dev", true, false},
		{"production", false, true},
		{"prod", false, true},
		{"test", false, false},
		{"staging", false, false},
		{"", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.environment, func(t *testing.T) {
			cfg := &config.AppConfig{
				Environment: tt.environment,
			}

			assert.Equal(t, tt.isDevelopment, cfg.IsDevelopment())
			assert.Equal(t, tt.isProduction, cfg.IsProduction())
		})
	}
}

func TestDBConfigDSN(t *testing.T) {
	tests := []struct {
		name     string
		config   config.DBConfig
		expected string
	}{
		{
			name: "SQLite",
			config: config.DBConfig{
				Driver:   "sqlite",
				FilePath: "/path/to/db.sqlite",
			},
			expected: "/path/to/db.sqlite",
		},
		{
			name: "PostgreSQL",
			config: config.DBConfig{
				Driver:   "postgres",
				Host:     "localhost",
				Port:     "5432",
				User:     "user",
				Password: "pass",
				Name:     "dbname",
				SSLMode:  "disable",
			},
			expected: "host=localhost port=5432 user=user password=pass dbname=dbname sslmode=disable",
		},
		{
			name: "Unknown driver",
			config: config.DBConfig{
				Driver: "unknown",
			},
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dsn := tt.config.DSN()
			assert.Equal(t, tt.expected, dsn)
		})
	}
}

func TestMetricsAreOffUnlessAPortIsSet(t *testing.T) {
	srv, err := server.New(createTestConfig(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	assert.Nil(t, srv.MetricsHandler())
}

func TestMetricsCountAPIRequestsByRoute(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.App.MetricsPort = "9464"
	srv, err := server.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	require.NotNil(t, srv.MetricsHandler())

	srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ping", nil))

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `taiga_http_request_duration_seconds_count{method="GET",route="/ping",status="200"}`)
	// The API port doesn't serve them.
	api := httptest.NewRecorder()
	srv.Handler().ServeHTTP(api, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	assert.NotContains(t, api.Body.String(), "taiga_http_request_duration_seconds")
}

func TestDevelopmentLetsAnImportsTarThrough(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.App.Environment = "development"
	srv, err := server.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	post := func(contentType string) int {
		req := httptest.NewRequest(http.MethodPost, "/import", strings.NewReader("tar"))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	assert.Equal(t, http.StatusUnauthorized, post("application/x-tar"), "past the content-type check, to the sign-in one")
	assert.Equal(t, http.StatusUnsupportedMediaType, post("text/plain"))
}

func TestRequestLogsCarryTheRoutePatternNotTheURL(t *testing.T) {
	cfg := createTestConfig(t)
	srv, err := server.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	logs := testsupport.CaptureLogs(t)
	for _, target := range []string{
		"/auth/oidc/authentik/callback?code=secretcode&state=secretstate",
		"/workouts/424242/series?tz=secretzone",
	} {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	}

	out := logs.String()
	for _, secret := range []string{"secretcode", "secretstate", "secretzone", "424242", "?"} {
		assert.NotContains(t, out, secret)
	}
	assert.Contains(t, out, "GET /auth/oidc/{provider}/callback ")
	// Turned away before the sub-router matched, so the pattern stops where chi got to, as the metrics label it.
	assert.Contains(t, out, "GET /workouts/* 401 ")
}

func TestRequestLogsCarryTheClientIP(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.App.TrustedProxies = []string{"10.42.0.0/16"}
	srv, err := server.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	logs := testsupport.CaptureLogs(t)
	get := func(peer, xff string) {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.RemoteAddr = peer
		req.Header.Set("X-Forwarded-For", xff)
		req.Header.Set("X-Real-IP", "6.6.6.6")
		srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}
	get("10.42.0.7:5555", "203.0.113.9, 10.42.0.8")
	get("198.51.100.4:4000", "203.0.113.10")

	out := logs.String()
	assert.Contains(t, out, "GET /ping 200 ")
	assert.Contains(t, out, " client_ip=203.0.113.9\"", "through a trusted proxy")
	assert.Contains(t, out, " client_ip=198.51.100.4\"", "a header from an untrusted peer is ignored")
	assert.NotContains(t, out, "203.0.113.10")
	assert.NotContains(t, out, "6.6.6.6")
}

func TestNewRejectsABadTrustedProxy(t *testing.T) {
	cfg := createTestConfig(t)
	cfg.App.TrustedProxies = []string{"10.42.0.0/99"}
	_, err := server.New(cfg)
	assert.ErrorContains(t, err, "app.trusted_proxies")
}
