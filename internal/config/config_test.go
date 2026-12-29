package config_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/config"
)

func TestLoadDefaults(t *testing.T) {
	// Clear any existing environment variables
	clearEnvVars(t)

	// Change to testdata directory temporarily
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	// Change to a directory without config files to test defaults
	tempDir := t.TempDir()
	err = os.Chdir(tempDir)
	require.NoError(t, err)

	cfg, err := config.Load("config")
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Test default values
	assert.Equal(t, "8080", cfg.App.Port)
	assert.Equal(t, "development", cfg.App.Environment)
	assert.Equal(t, "sqlite", cfg.Db.Driver)
	assert.Equal(t, "localhost", cfg.Db.Host)
	assert.Equal(t, "5432", cfg.Db.Port)
	assert.Equal(t, "taiga", cfg.Db.Name)
	assert.Equal(t, "disable", cfg.Db.SSLMode)
	assert.Equal(t, "./data.db", cfg.Db.FilePath)
	assert.Equal(t, int64(32<<20), cfg.App.MaxUploadBytes)
}

func TestLoadFullConfig(t *testing.T) {
	clearEnvVars(t)

	// Change to testdata directory
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	err = os.Chdir("testdata")
	require.NoError(t, err)

	// Copy config-full.yaml to config.yaml
	copyFile(t, "config-full.yaml", "config.yaml")
	defer func() { _ = os.Remove("config.yaml") }()

	cfg, err := config.Load("config")
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Test loaded values
	assert.Equal(t, "9090", cfg.App.Port)
	assert.Equal(t, "production", cfg.App.Environment)
	assert.Equal(t, "postgres", cfg.Db.Driver)
	assert.Equal(t, "db.example.com", cfg.Db.Host)
	assert.Equal(t, "5433", cfg.Db.Port)
	assert.Equal(t, "testuser", cfg.Db.User)
	assert.Equal(t, "testpass", cfg.Db.Password)
	assert.Equal(t, "testdb", cfg.Db.Name)
	assert.Equal(t, "require", cfg.Db.SSLMode)
	assert.Equal(t, "/custom/path.db", cfg.Db.FilePath)
}

func TestLoadPartialConfig(t *testing.T) {
	clearEnvVars(t)

	// Change to testdata directory
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	err = os.Chdir("testdata")
	require.NoError(t, err)

	// Copy config-partial.yaml to config.yaml
	copyFile(t, "config-partial.yaml", "config.yaml")
	defer func() { _ = os.Remove("config.yaml") }()

	cfg, err := config.Load("config")
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Test partial config with defaults
	assert.Equal(t, "3000", cfg.App.Port)
	assert.Equal(t, "development", cfg.App.Environment) // default
	assert.Equal(t, "sqlite", cfg.Db.Driver)
	assert.Equal(t, "localhost", cfg.Db.Host) // default
	assert.Equal(t, "5432", cfg.Db.Port)      // default
	assert.Equal(t, "./test.db", cfg.Db.FilePath)
}

func TestEnvironmentVariables(t *testing.T) {
	clearEnvVars(t)

	// Set environment variables
	t.Setenv("TAIGA_APP_PORT", "7777")
	t.Setenv("TAIGA_APP_ENVIRONMENT", "testing")
	t.Setenv("TAIGA_DB_DRIVER", "postgres")
	t.Setenv("TAIGA_DB_HOST", "env-db-host")
	t.Setenv("TAIGA_DB_USER", "env-user")
	t.Setenv("TAIGA_APP_MAX_UPLOAD_BYTES", "1048576")

	// Change to a directory without config files
	tempDir := t.TempDir()
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	err = os.Chdir(tempDir)
	require.NoError(t, err)

	cfg, err := config.Load("config")
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Environment variables should override defaults
	assert.Equal(t, "7777", cfg.App.Port)
	assert.Equal(t, "testing", cfg.App.Environment)
	assert.Equal(t, "postgres", cfg.Db.Driver)
	assert.Equal(t, "env-db-host", cfg.Db.Host)
	assert.Equal(t, "env-user", cfg.Db.User)
	assert.Equal(t, int64(1<<20), cfg.App.MaxUploadBytes)
	// Defaults should still apply for unset env vars
	assert.Equal(t, "5432", cfg.Db.Port)
	assert.Equal(t, "taiga", cfg.Db.Name)
}

// A file uploaded must import back from the user's export, so the upload cap stays within the import's per-file limit.
func TestMaxUploadBytesIsBounded(t *testing.T) {
	clearEnvVars(t)
	t.Chdir(t.TempDir())

	for value, ok := range map[string]bool{
		"0":  false,
		"-1": false,
		fmt.Sprint(config.MaxImportFileBytes + 1): false,
		fmt.Sprint(config.MaxImportFileBytes):     true,
		"1":                                       true,
	} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("TAIGA_APP_MAX_UPLOAD_BYTES", value)
			cfg, err := config.Load("config")
			if !ok {
				assert.ErrorContains(t, err, "app.max_upload_bytes")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, value, fmt.Sprint(cfg.App.MaxUploadBytes))
		})
	}
}

// From env, app.trusted_proxies is comma-separated; a bad entry stops the boot rather than trusting less (or more) than meant.
func TestTrustedProxies(t *testing.T) {
	clearEnvVars(t)
	t.Chdir(t.TempDir())

	cfg, err := config.Load("config")
	require.NoError(t, err)
	assert.Empty(t, cfg.App.TrustedProxies, "trusts no proxy unless told")

	t.Setenv("TAIGA_APP_TRUSTED_PROXIES", "10.42.0.0/16,fd00:42::/48")
	cfg, err = config.Load("config")
	require.NoError(t, err)
	assert.Equal(t, []string{"10.42.0.0/16", "fd00:42::/48"}, cfg.App.TrustedProxies)

	t.Setenv("TAIGA_APP_TRUSTED_PROXIES", "10.42.0.0/16,10.0.0.0/33")
	_, err = config.Load("config")
	assert.ErrorContains(t, err, "app.trusted_proxies")
}

// A deployment configured only by env must reach keys that have no default.
func TestEnvironmentVariablesReachKeysWithoutDefaults(t *testing.T) {
	clearEnvVars(t)
	t.Setenv("TAIGA_DB_MIGRATION_PATH", "/migrations")
	t.Setenv("TAIGA_TOKENS_PRIVATE_KEY_PATH", "/jwt/private.pem")
	t.Setenv("TAIGA_TOKENS_PUBLIC_KEY_PATH", "/jwt/public.pem")
	t.Setenv("TAIGA_TOKENS_ISSUER", "https://taiga.example.com")
	t.Setenv("TAIGA_TOKENS_AUDIENCE", "taiga-api")
	t.Setenv("TAIGA_FILE_REPO_S3_BUCKET", "bucket")
	t.Setenv("TAIGA_WEATHER_PROVIDER", "open-meteo")
	t.Chdir(t.TempDir())

	cfg, err := config.Load("config")
	require.NoError(t, err)

	assert.Equal(t, "/migrations", cfg.Db.MigrationPath)
	assert.Equal(t, "/jwt/private.pem", cfg.Tokens.PrivateKeyPath)
	assert.Equal(t, "/jwt/public.pem", cfg.Tokens.PublicKeyPath)
	assert.Equal(t, "https://taiga.example.com", cfg.TokenIssuer())
	assert.Equal(t, "taiga-api", cfg.TokenAudience())
	assert.Equal(t, "bucket", cfg.FileRepo.S3Bucket)
	assert.Equal(t, "open-meteo", cfg.Weather.Provider)
}

func TestEnvironmentVariablesOverrideConfig(t *testing.T) {
	clearEnvVars(t)

	// Set environment variables that should override config file
	t.Setenv("TAIGA_APP_PORT", "8888")
	t.Setenv("TAIGA_DB_DRIVER", "sqlite")

	// Change to testdata directory
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	err = os.Chdir("testdata")
	require.NoError(t, err)

	// Copy config-full.yaml to config.yaml
	copyFile(t, "config-full.yaml", "config.yaml")
	defer func() { _ = os.Remove("config.yaml") }()

	cfg, err := config.Load("config")
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Environment variables should override config file
	assert.Equal(t, "8888", cfg.App.Port)              // from env
	assert.Equal(t, "sqlite", cfg.Db.Driver)           // from env
	assert.Equal(t, "production", cfg.App.Environment) // from config file
	assert.Equal(t, "db.example.com", cfg.Db.Host)     // from config file
}

func TestDSNPostgreSQL(t *testing.T) {
	db := &config.DBConfig{
		Driver:   "postgres",
		Host:     "localhost",
		Port:     "5432",
		User:     "testuser",
		Password: "testpass",
		Name:     "testdb",
		SSLMode:  "disable",
	}

	expected := "host=localhost port=5432 user=testuser password=testpass dbname=testdb sslmode=disable"
	assert.Equal(t, expected, db.DSN())
}

func TestDSNPostgreSQLQuotesWhatNeedsIt(t *testing.T) {
	db := &config.DBConfig{
		Driver:   "postgres",
		Host:     "/run/postgresql",
		Port:     "5432",
		User:     "testuser",
		Password: "",
		Name:     "it's a db",
		SSLMode:  "disable",
	}

	// Bare, the empty password would take "dbname=..." as its value and the name would stop at its first space.
	expected := `host=/run/postgresql port=5432 user=testuser password='' dbname='it\'s a db' sslmode=disable`
	assert.Equal(t, expected, db.DSN())
}

func TestDSNSQLite(t *testing.T) {
	db := &config.DBConfig{
		Driver:   "sqlite",
		FilePath: "./test.db",
	}

	assert.Equal(t, "./test.db", db.DSN())
}

func TestDSNUnknownDriver(t *testing.T) {
	db := &config.DBConfig{
		Driver: "unknown",
	}

	assert.Equal(t, "", db.DSN())
}

func TestIsDevelopment(t *testing.T) {
	tests := []struct {
		env      string
		expected bool
	}{
		{"development", true},
		{"dev", true},
		{"production", false},
		{"prod", false},
		{"testing", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.env, func(t *testing.T) {
			cfg := &config.AppConfig{Environment: tt.env}
			assert.Equal(t, tt.expected, cfg.IsDevelopment())
		})
	}
}

func TestIsProduction(t *testing.T) {
	tests := []struct {
		env      string
		expected bool
	}{
		{"production", true},
		{"prod", true},
		{"development", false},
		{"dev", false},
		{"testing", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.env, func(t *testing.T) {
			cfg := &config.AppConfig{Environment: tt.env}
			assert.Equal(t, tt.expected, cfg.IsProduction())
		})
	}
}

func TestInvalidConfigFile(t *testing.T) {
	clearEnvVars(t)

	// Create invalid YAML file
	tempDir := t.TempDir()
	invalidConfigPath := tempDir + "/config.yaml"
	err := os.WriteFile(invalidConfigPath, []byte("invalid: yaml: content: ["), 0644)
	require.NoError(t, err)

	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	err = os.Chdir(tempDir)
	require.NoError(t, err)

	cfg, err := config.Load("config")
	assert.Nil(t, cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "error reading config file")
}

func TestInvalidConfigStructure(t *testing.T) {
	clearEnvVars(t)

	// Change to testdata directory
	oldWd, err := os.Getwd()
	require.NoError(t, err)
	defer func() { _ = os.Chdir(oldWd) }()

	err = os.Chdir("testdata")
	require.NoError(t, err)

	// Copy config-invalid-structure.yaml to config.yaml
	copyFile(t, "config-invalid-structure.yaml", "config.yaml")
	defer func() { _ = os.Remove("config.yaml") }()

	cfg, err := config.Load("config")
	assert.Nil(t, cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "error unmarshaling config")
}

// Helper functions

func clearEnvVars(t *testing.T) {
	envVars := []string{
		"TAIGA_APP_PORT",
		"TAIGA_APP_ENVIRONMENT",
		"TAIGA_DB_DRIVER",
		"TAIGA_DB_HOST",
		"TAIGA_DB_PORT",
		"TAIGA_DB_USER",
		"TAIGA_DB_PASSWORD",
		"TAIGA_DB_NAME",
		"TAIGA_DB_SSLMODE",
		"TAIGA_DB_FILEPATH",
	}

	for _, env := range envVars {
		t.Setenv(env, "")
	}
}

func copyFile(t *testing.T, src, dst string) {
	data, err := os.ReadFile(src)
	require.NoError(t, err)
	err = os.WriteFile(dst, data, 0644)
	require.NoError(t, err)
}

func TestRegistrationOpen(t *testing.T) {
	for _, tc := range []struct {
		environment, registration string
		want                      bool
		wantErr                   bool
	}{
		{"development", "", true, false},
		{"production", "", false, false},
		{"test", "", false, false},
		{"production", "open", true, false},
		{"development", "closed", false, false},
		{"production", "Open", false, true},
	} {
		cfg := &config.Config{App: config.AppConfig{Environment: tc.environment}, Auth: config.AuthConfig{Registration: tc.registration}}
		got, err := cfg.RegistrationOpen()
		if tc.wantErr {
			assert.Error(t, err, "%+v", tc)
			assert.False(t, got, "an invalid value must not open registration")
			continue
		}
		require.NoError(t, err, "%+v", tc)
		assert.Equal(t, tc.want, got, "%+v", tc)
	}
}

func TestRegistrationFromEnv(t *testing.T) {
	clearEnvVars(t)
	t.Setenv("TAIGA_AUTH_REGISTRATION", "closed")
	t.Chdir(t.TempDir())

	cfg, err := config.Load("config")
	require.NoError(t, err)
	assert.Equal(t, "closed", cfg.Auth.Registration)
}

func TestOIDCProvidersFromFile(t *testing.T) {
	clearEnvVars(t)
	t.Chdir("testdata")
	copyFile(t, "config-oidc.yaml", "config.yaml")
	t.Cleanup(func() { _ = os.Remove("config.yaml") })

	cfg, err := config.Load("config")
	require.NoError(t, err)
	assert.False(t, cfg.Auth.PasswordLogin)
	assert.Equal(t, "https://taiga.example.com/api", cfg.Auth.APIBase())
	require.Len(t, cfg.Auth.OIDC, 1)
	p := cfg.Auth.OIDC[0]
	assert.Equal(t, "authentik", p.Name)
	assert.Equal(t, "https://auth.example.com/application/o/taiga/", p.Issuer)
	assert.Equal(t, "/run/secrets/taiga-oidc-authentik", p.ClientSecretFile)
	assert.Equal(t, []string{"openid", "email", "profile"}, p.Scopes)
	require.NotNil(t, p.AllowSignup)
	assert.False(t, *p.AllowSignup)
	assert.True(t, p.LinkByVerifiedEmail)
}

func TestOIDCProvidersFromEnvJSON(t *testing.T) {
	clearEnvVars(t)
	t.Setenv("TAIGA_AUTH_OIDC", `[{"name":"authentik","issuer":"https://auth.example.com/","client_id":"taiga","client_secret_file":"/s"}]`)
	t.Setenv("TAIGA_AUTH_API_BASE_URL", "https://api.example.com/")
	t.Chdir(t.TempDir())

	cfg, err := config.Load("config")
	require.NoError(t, err)
	assert.True(t, cfg.Auth.PasswordLogin, "password login defaults on")
	assert.Equal(t, "https://api.example.com", cfg.Auth.APIBase())
	require.Len(t, cfg.Auth.OIDC, 1)
	assert.Equal(t, "taiga", cfg.Auth.OIDC[0].ClientID)
	assert.Nil(t, cfg.Auth.OIDC[0].AllowSignup)

	t.Setenv("TAIGA_AUTH_OIDC", `not json`)
	_, err = config.Load("config")
	assert.ErrorContains(t, err, "JSON list of providers")
}

// The sign-in rate limits are on with safe defaults; each can be set from env, and a limit that would refuse everything stops the boot.
func TestRateLimits(t *testing.T) {
	clearEnvVars(t)
	t.Chdir(t.TempDir())

	cfg, err := config.Load("config")
	require.NoError(t, err)
	rl := cfg.Auth.RateLimits
	assert.True(t, rl.Enabled, "on unless turned off")
	assert.Equal(t, config.DefaultRateLimitKeys, rl.MaxKeys)
	assert.Equal(t, config.RateLimit{Burst: 10, Every: time.Minute}, rl.LoginIP)
	assert.Equal(t, config.RateLimit{Burst: 5, Every: 2 * time.Minute}, rl.LoginEmail)
	for name, l := range rl.Limits() {
		assert.Positive(t, l.Burst, name)
		assert.Positive(t, l.Every, name)
	}

	t.Setenv("TAIGA_AUTH_RATE_LIMITS_LOGIN_EMAIL_BURST", "3")
	t.Setenv("TAIGA_AUTH_RATE_LIMITS_LOGIN_EMAIL_EVERY", "10m")
	t.Setenv("TAIGA_AUTH_RATE_LIMITS_MAX_KEYS", "500")
	cfg, err = config.Load("config")
	require.NoError(t, err)
	assert.Equal(t, config.RateLimit{Burst: 3, Every: 10 * time.Minute}, cfg.Auth.RateLimits.LoginEmail)
	assert.Equal(t, 500, cfg.Auth.RateLimits.MaxKeys)

	t.Setenv("TAIGA_AUTH_RATE_LIMITS_LOGIN_EMAIL_BURST", "0")
	_, err = config.Load("config")
	assert.ErrorContains(t, err, "auth.rate_limits.login_email")

	t.Setenv("TAIGA_AUTH_RATE_LIMITS_ENABLED", "false")
	cfg, err = config.Load("config")
	require.NoError(t, err, "a limit turned off isn't checked")
	assert.False(t, cfg.Auth.RateLimits.Enabled)
}
