package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"

	"gitea.deepak.science/deepak/taiga/internal/clientip"
)

// DefaultMaxUploadBytes is app.max_upload_bytes unless set.
const DefaultMaxUploadBytes = 32 << 20

// MaxImportFileBytes bounds one file in a POST /import, and so app.max_upload_bytes too: anything uploaded must import back from the user's export.
const MaxImportFileBytes = 64 << 20

// Config represents the application configuration
type AppConfig struct {
	Port        string `mapstructure:"port"`
	Environment string `mapstructure:"environment"`
	// Where GET /metrics is served, apart from the API so the frontend's proxy never reaches it; empty for off.
	MetricsPort string `mapstructure:"metrics_port"`
	// The largest POST /activity_files body accepted, form included; the frontend's nginx allows the same 32MiB.
	MaxUploadBytes int64 `mapstructure:"max_upload_bytes"`
	// The proxies (CIDRs, or bare addresses) whose X-Forwarded-For is believed, for the client IP (internal/clientip); empty trusts none. From env, comma-separated.
	TrustedProxies []string `mapstructure:"trusted_proxies"`
}

type TokensConfig struct {
	PrivateKeyPath string `mapstructure:"private_key_path"`
	PublicKeyPath  string `mapstructure:"public_key_path"`
	// The iss tokens are signed with and must carry; empty means auth.public_base_url, else "taiga".
	Issuer string `mapstructure:"issuer"`
	// The aud tokens are signed with and must carry; empty means "taiga".
	Audience string `mapstructure:"audience"`
}

// DefaultTokenName is the issuer without auth.public_base_url, and the audience, unless tokens.issuer or tokens.audience say otherwise.
const DefaultTokenName = "taiga"

// TokenIssuer is the issuer tokens are signed with and checked for: tokens.issuer, else auth.public_base_url (so two deployments sharing a keypair still can't take each other's tokens), else "taiga".
func (c *Config) TokenIssuer() string {
	switch {
	case c.Tokens.Issuer != "":
		return c.Tokens.Issuer
	case c.Auth.PublicBaseURL != "":
		return strings.TrimSuffix(c.Auth.PublicBaseURL, "/")
	default:
		return DefaultTokenName
	}
}

// TokenAudience is the audience tokens are signed with and checked for: tokens.audience, else "taiga".
func (c *Config) TokenAudience() string {
	if c.Tokens.Audience != "" {
		return c.Tokens.Audience
	}
	return DefaultTokenName
}

// DB holds database configuration
type DBConfig struct {
	Driver        string `mapstructure:"driver"` // "postgres" or "sqlite"
	Host          string `mapstructure:"host"`
	Port          string `mapstructure:"port"`
	User          string `mapstructure:"user"`
	Password      string `mapstructure:"password"`
	Name          string `mapstructure:"name"`
	SSLMode       string `mapstructure:"ssl_mode"`
	FilePath      string `mapstructure:"filepath"`      // for sqlite
	DropOnStart   bool   `mapstructure:"drop_on_start"` // dev only
	AutoMigrateUp bool   `mapstructure:"auto_migrate_up"`
	MigrationPath string `mapstructure:"migration_path"`
}

type FileRepoConfig struct {
	Type         string `mapstructure:"type"`          // "local" or "s3"
	AssetPath    string `mapstructure:"asset_path"`    // for local storage
	PrefixLength int    `mapstructure:"prefix_length"` // directory structure depth
	S3Bucket     string `mapstructure:"s3_bucket"`     // S3 bucket name
	S3Region     string `mapstructure:"s3_region"`     // S3 region
	S3Prefix     string `mapstructure:"s3_prefix"`     // S3 key prefix
}

type AuthConfig struct {
	// "open" or "closed"; empty means open in development and closed everywhere else.
	Registration string `mapstructure:"registration"`
	// False turns off /auth/register and /auth/tokens, for a deployment that signs in only through OIDC.
	PasswordLogin bool `mapstructure:"password_login"`
	// The frontend's origin as the browser sees it; a provider sign-in ends with a redirect there.
	PublicBaseURL string `mapstructure:"public_base_url"`
	// Where the browser reaches this API, for the callback URL registered with each provider; defaults to public_base_url + "/api", the frontend's proxy.
	APIBaseURL string         `mapstructure:"api_base_url"`
	OIDC       []OIDCProvider `mapstructure:"oidc"`
	// Emails whose accounts hold the admin role once the email is verified, beside those cmd/admin grants it to; from env, comma-separated.
	Admins []string `mapstructure:"admins"`
	// Token buckets on the sign-in endpoints (docs/rate-limits.md).
	RateLimits RateLimitsConfig `mapstructure:"rate_limits"`
}

// RateLimitsConfig shapes the sign-in rate limits: one bucket per key, Burst requests at once and then one every Every (docs/rate-limits.md).
type RateLimitsConfig struct {
	// On unless set false.
	Enabled bool `mapstructure:"enabled"`
	// The most keys each limit keeps a bucket for; past it the least recently used goes.
	MaxKeys int `mapstructure:"max_keys"`
	// POST /auth/tokens per client IP, and per email whatever the IP.
	LoginIP    RateLimit `mapstructure:"login_ip"`
	LoginEmail RateLimit `mapstructure:"login_email"`
	// POST /auth/device, per client IP.
	Device RateLimit `mapstructure:"device"`
	// POST /auth/device/token, per client IP.
	DeviceToken RateLimit `mapstructure:"device_token"`
	// POST /auth/tokens/refresh, per client IP.
	Refresh RateLimit `mapstructure:"refresh"`
	// GET /auth/oidc/{provider}/login, per client IP.
	OIDCLogin RateLimit `mapstructure:"oidc_login"`
}

// RateLimit is one bucket: Burst requests at once, then one every Every.
type RateLimit struct {
	Burst int           `mapstructure:"burst"`
	Every time.Duration `mapstructure:"every"`
}

// defaultRateLimits are auth.rate_limits unless set: loose enough that a person or a CLI never meets them, tight enough to make guessing slow.
var defaultRateLimits = map[string]RateLimit{
	"login_ip":     {Burst: 10, Every: time.Minute},
	"login_email":  {Burst: 5, Every: 2 * time.Minute},
	"device":       {Burst: 5, Every: time.Minute},
	"device_token": {Burst: 30, Every: 2 * time.Second},
	"refresh":      {Burst: 30, Every: 10 * time.Second},
	"oidc_login":   {Burst: 10, Every: 30 * time.Second},
}

// DefaultRateLimitKeys is auth.rate_limits.max_keys unless set.
const DefaultRateLimitKeys = 10000

// OIDCProvider is one OpenID Connect provider to offer at sign-in; its endpoints come from the issuer's discovery document.
// The json tags let TAIGA_AUTH_OIDC hold the list as JSON.
type OIDCProvider struct {
	// Short and URL-safe: it's in the callback path.
	Name             string   `mapstructure:"name" json:"name"`
	DisplayName      string   `mapstructure:"display_name" json:"display_name"`
	Issuer           string   `mapstructure:"issuer" json:"issuer"`
	ClientID         string   `mapstructure:"client_id" json:"client_id"`
	ClientSecretFile string   `mapstructure:"client_secret_file" json:"client_secret_file"`
	Scopes           []string `mapstructure:"scopes" json:"scopes"`
	// Nil means true: an unknown identity gets a new account.
	AllowSignup *bool `mapstructure:"allow_signup" json:"allow_signup"`
	// Sign an unknown identity into the account with the same email, only when the provider says the email is verified.
	LinkByVerifiedEmail bool `mapstructure:"link_by_verified_email" json:"link_by_verified_email"`
}

// WeatherConfig turns on looking up the weather for workouts, which tells the provider roughly where and on which days the user ran (docs/weather.md).
type WeatherConfig struct {
	// "open-meteo", or empty for off.
	Provider string `mapstructure:"provider"`
	// Where to reach it; empty means the provider's own address.
	BaseURL string `mapstructure:"base_url"`
}

// SourcesConfig turns on importing from accounts elsewhere (docs/sources.md).
type SourcesConfig struct {
	Coros CorosConfig `mapstructure:"coros"`
}

// CorosConfig lets users connect their COROS accounts, which registers this deployment with COROS and then asks it hourly for each connected user's new activities.
type CorosConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// The MCP server to use; empty means COROS's own.
	Endpoint string `mapstructure:"endpoint"`
}

type Config struct {
	App      AppConfig      `mapstructure:"app"`
	Auth     AuthConfig     `mapstructure:"auth"`
	Db       DBConfig       `mapstructure:"db"`
	Tokens   TokensConfig   `mapstructure:"tokens"`
	FileRepo FileRepoConfig `mapstructure:"file_repo"`
	Weather  WeatherConfig  `mapstructure:"weather"`
	Sources  SourcesConfig  `mapstructure:"sources"`
}

// Load reads configuration from environment variables and config files
// send in filename so we can support some args for it
func Load(filename string) (*Config, error) {
	v := viper.New()

	// Set defaults
	v.SetDefault("app.port", "8080")
	v.SetDefault("app.environment", "development")
	v.SetDefault("app.max_upload_bytes", DefaultMaxUploadBytes)

	v.SetDefault("db.driver", "sqlite")
	v.SetDefault("db.host", "localhost")
	v.SetDefault("db.port", "5432")
	v.SetDefault("db.user", "")
	v.SetDefault("db.password", "")
	v.SetDefault("db.name", "taiga")
	v.SetDefault("db.ssl_mode", "disable")
	v.SetDefault("db.filepath", "./data.db")
	v.SetDefault("db.drop_on_start", false)
	v.SetDefault("db.auto_migrate_up", true)

	v.SetDefault("file_repo.type", "local")
	v.SetDefault("file_repo.asset_path", "local/filerepo/")
	v.SetDefault("file_repo.prefix_length", 2)

	v.SetDefault("auth.password_login", true)
	v.SetDefault("auth.rate_limits.enabled", true)
	v.SetDefault("auth.rate_limits.max_keys", DefaultRateLimitKeys)
	for name, l := range defaultRateLimits {
		v.SetDefault("auth.rate_limits."+name+".burst", l.Burst)
		v.SetDefault("auth.rate_limits."+name+".every", l.Every.String())
	}

	// Environment variable support
	v.SetEnvPrefix("TAIGA")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	// AutomaticEnv only reaches keys viper already knows, so a key with no default (e.g. db.migration_path) would ignore its env var unless bound.
	bindEnvs(v, reflect.TypeFor[Config](), "")

	// Try to read config file if it exists
	v.SetConfigName(filename)
	v.SetConfigType("yaml")
	v.AddConfigPath(".")

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("error reading config file: %w", err)
		}
		// Config file not found is OK, we'll use defaults and env vars
	}

	var config Config
	if err := v.Unmarshal(&config, viper.DecodeHook(mapstructure.ComposeDecodeHookFunc(
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.StringToSliceHookFunc(","),
		oidcFromJSON,
	))); err != nil {
		return nil, fmt.Errorf("error unmarshaling config: %w", err)
	}

	if n := config.App.MaxUploadBytes; n <= 0 || n > MaxImportFileBytes {
		return nil, fmt.Errorf("app.max_upload_bytes must be between 1 and %d, the import's per-file limit; got %d", MaxImportFileBytes, n)
	}

	if _, err := clientip.New(config.App.TrustedProxies); err != nil {
		return nil, err
	}

	if err := config.Auth.RateLimits.validate(); err != nil {
		return nil, err
	}

	return &config, nil
}

// DSN returns the database connection string
func (d *DBConfig) DSN() string {
	switch d.Driver {
	case "postgres":
		return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
			dsnValue(d.Host), dsnValue(d.Port), dsnValue(d.User), dsnValue(d.Password), dsnValue(d.Name), dsnValue(d.SSLMode))
	case "sqlite":
		return d.FilePath
	default:
		return ""
	}
}

// dsnValue quotes a keyword/value DSN's value when it has to be: left bare, an empty one swallows the next keyword and one with a space is cut short.
func dsnValue(v string) string {
	if v != "" && !strings.ContainsAny(v, " \t\n\r\v\f'\\") {
		return v
	}
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// IsDevelopment returns true if running in development mode
func (a *AppConfig) IsDevelopment() bool {
	return a.Environment == "development" || a.Environment == "dev"
}

// RegistrationOpen reports whether POST /auth/register accepts new users.
// An unrecognised value is an error rather than a guess, so a typo can't leave registration open.
func (c *Config) RegistrationOpen() (bool, error) {
	switch c.Auth.Registration {
	case "":
		return c.App.IsDevelopment(), nil
	case "open":
		return true, nil
	case "closed":
		return false, nil
	default:
		return false, fmt.Errorf("auth.registration must be \"open\" or \"closed\", got %q", c.Auth.Registration)
	}
}

// APIBase is where the browser reaches this API, without a trailing slash.
func (a *AuthConfig) APIBase() string {
	if a.APIBaseURL != "" {
		return strings.TrimSuffix(a.APIBaseURL, "/")
	}
	return strings.TrimSuffix(a.PublicBaseURL, "/") + "/api"
}

// oidcFromJSON reads the provider list from an env var, which can only hold a string.
func oidcFromJSON(from reflect.Type, to reflect.Type, data any) (any, error) {
	if from.Kind() != reflect.String || to != reflect.TypeFor[[]OIDCProvider]() {
		return data, nil
	}
	var providers []OIDCProvider
	if err := json.Unmarshal([]byte(data.(string)), &providers); err != nil {
		return nil, fmt.Errorf("auth.oidc from the environment must be a JSON list of providers: %w", err)
	}
	return providers, nil
}

// IsProduction returns true if running in production mode
func (a *AppConfig) IsProduction() bool {
	return a.Environment == "production" || a.Environment == "prod"
}

// bindEnvs binds every mapstructure key in t, so each config field can be set from TAIGA_<SECTION>_<KEY>.
func bindEnvs(v *viper.Viper, t reflect.Type, prefix string) {
	for field := range t.Fields() {
		key := field.Tag.Get("mapstructure")
		if key == "" {
			continue
		}
		if prefix != "" {
			key = prefix + "." + key
		}
		if field.Type.Kind() == reflect.Struct {
			bindEnvs(v, field.Type, key)
			continue
		}
		_ = v.BindEnv(key)
	}
}

// Limits names each limit as its config key does, which is also its metrics label.
func (c *RateLimitsConfig) Limits() map[string]RateLimit {
	return map[string]RateLimit{
		"login_ip":     c.LoginIP,
		"login_email":  c.LoginEmail,
		"device":       c.Device,
		"device_token": c.DeviceToken,
		"refresh":      c.Refresh,
		"oidc_login":   c.OIDCLogin,
	}
}

// validate refuses a limit that would turn every request away or none, rather than guess what was meant.
func (c *RateLimitsConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	if c.MaxKeys < 1 {
		return fmt.Errorf("auth.rate_limits.max_keys must be at least 1; got %d", c.MaxKeys)
	}
	for name, l := range c.Limits() {
		if l.Burst < 1 || l.Every <= 0 {
			return fmt.Errorf("auth.rate_limits.%s needs a burst of at least 1 and a positive interval; got burst %d, every %s", name, l.Burst, l.Every)
		}
	}
	return nil
}
