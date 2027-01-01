package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/redis/go-redis/v9"
	"github.com/spf13/viper"
)

type Config struct {
	Environment         string        `mapstructure:"ENVIRONMENT"`
	ServerAddress       string        `mapstructure:"SERVER_ADDRESS"`
	DBSource            string        `mapstructure:"DB_SOURCE"`
	AccessTokenDuration time.Duration `mapstructure:"ACCESS_TOKEN_DURATION"`
	// RefreshTokenDuration is a refresh token's lifetime. Refresh tokens
	// rotate, so it's the idle timeout: a user who doesn't come back within
	// it logs in again. Optional, defaults to DefaultRefreshTokenDuration.
	RefreshTokenDuration time.Duration `mapstructure:"REFRESH_TOKEN_DURATION"`
	// UntrustedSessionDuration caps a login from an untrusted device (one
	// without trust_device): its refresh tokens still rotate, but none lives
	// past login + this. A trusted device's session slides with no cap.
	// Optional, defaults to DefaultUntrustedSessionDuration.
	UntrustedSessionDuration time.Duration `mapstructure:"UNTRUSTED_SESSION_DURATION"`
	TokenIssuer              string        `mapstructure:"TOKEN_ISSUER"`
	// ClientID is the access token's audience (`aud`), checked on verify.
	ClientID         string `mapstructure:"CLIENT_ID"`
	ECPrivateKeyPath string `mapstructure:"EC_PRIVATE_KEY_PATH"`
	ECPublicKeyPath  string `mapstructure:"EC_PUBLIC_KEY_PATH"`
	// ECPublicKeyPathsPrevious (EC_PUBLIC_KEY_PATHS_PREVIOUS) are the public
	// keys of earlier signing keys, comma separated: a token signed with one
	// still verifies, so a planned rotation signs nobody out (decision 0044).
	// Optional; empty after a leak, and once every token of an old key has
	// expired (REFRESH_TOKEN_DURATION after the rotation).
	ECPublicKeyPathsPrevious []string `mapstructure:"EC_PUBLIC_KEY_PATHS_PREVIOUS"`
	// CookieSecure marks the auth cookies Secure (HTTPS only). Optional,
	// defaults to true; false (plain-HTTP local development) is refused
	// outside development (decision 0021, amended 2026-12-31).
	CookieSecure bool `mapstructure:"COOKIE_SECURE"`
	// CookieDomain is the auth cookies' Domain attribute. Optional — empty
	// means a host-only cookie.
	CookieDomain string `mapstructure:"COOKIE_DOMAIN"`
	// LogFormat is text (default, for development) or json (production).
	LogFormat string `mapstructure:"LOG_FORMAT"`
	// LogLevel is the minimum level logged: debug, info (default), warn or
	// error.
	LogLevel string `mapstructure:"LOG_LEVEL"`
	// TrustedProxies are the reverse proxies (IPs or CIDRs) whose
	// X-Forwarded-For / X-Real-IP gin believes when it works out the client's
	// IP (the per-IP rate limit, the access log). Comma separated; required
	// outside development (decision 0021, amended 2026-12-31): the proxy's
	// address, or "none" alone (stored as platformconstant.NoTrustedProxies)
	// when clients connect directly. Empty (development only) and none both
	// trust no proxy, so the client IP is the connection's address. Behind a
	// proxy, list it — otherwise every client shares its IP.
	TrustedProxies []string `mapstructure:"TRUSTED_PROXIES"`
	// AllowedOrigins (ALLOWED_ORIGINS) are the browser origins allowed to call
	// the API with credentials: one list for CORS and the origin guard.
	// Optional, comma separated; each entry is scheme://host[:port], stored
	// normalised (lowercase, no trailing /). Empty turns both off.
	AllowedOrigins []string `mapstructure:"ALLOWED_ORIGINS"`
	// SMTPHost / SMTPPort / SMTPUsername / SMTPPassword / SMTPFrom are the
	// outgoing mail server (password reset, email verification). Port 465 is
	// implicit TLS, any other requires STARTTLS. SMTP_HOST and SMTP_FROM (an
	// address) are required except in development, where an empty SMTP_HOST
	// logs each email's recipient and subject (never its body, decision 0040)
	// instead of sending it. SMTP_PORT defaults to 587.
	SMTPHost     string `mapstructure:"SMTP_HOST"`
	SMTPPort     int    `mapstructure:"SMTP_PORT"`
	SMTPUsername string `mapstructure:"SMTP_USERNAME"`
	SMTPPassword string `mapstructure:"SMTP_PASSWORD"`
	SMTPFrom     string `mapstructure:"SMTP_FROM"`
	// AppBaseURL is the front end's base URL (http(s)://host[/path], no
	// trailing /); the links in emails are built on it. Required.
	AppBaseURL string `mapstructure:"APP_BASE_URL"`
	// ActivityLogRetention is how long api_activity_logs rows are kept (the
	// cleanup worker deletes older ones). Optional, defaults to
	// DefaultActivityLogRetention; 0 keeps them forever.
	ActivityLogRetention time.Duration `mapstructure:"ACTIVITY_LOG_RETENTION"`
	// MaxRequestBodyBytes (MAX_REQUEST_BODY_BYTES) caps every request body
	// (middleware.MaxBody, decision 0031): a bigger one is a 413. Optional,
	// defaults to DefaultMaxRequestBodyBytes; at least MinRequestBodyBytes. A
	// route that takes bigger bodies (a file upload) raises its own limit.
	MaxRequestBodyBytes int64 `mapstructure:"MAX_REQUEST_BODY_BYTES"`
	// TelegramBotToken / TelegramChatID send ops alerts (panics, failed
	// background jobs) to a Telegram chat. Optional, both or neither; neither
	// turns alerts off. The token is a secret: never logged.
	TelegramBotToken string `mapstructure:"TELEGRAM_BOT_TOKEN"`
	TelegramChatID   string `mapstructure:"TELEGRAM_CHAT_ID"`
	// RedisURL (redis:// or rediss://, Redis ≥ 7) moves the rate limits to
	// Redis so every replica counts together. Optional: empty keeps them in
	// memory (one instance). A secret when it carries a password: never
	// logged.
	RedisURL string `mapstructure:"REDIS_URL"`
	// MetricsAddress (METRICS_ADDRESS, host:port, ":9091" in the container)
	// is where /metrics is served, on a listener of its own (decision 0038).
	// Optional: empty serves no metrics. Never the API's port, never behind
	// the reverse proxy: compose publishes it on 127.0.0.1 only.
	MetricsAddress string `mapstructure:"METRICS_ADDRESS"`
	// OTLPEndpoint (OTEL_EXPORTER_OTLP_ENDPOINT, http[s]://host[:port]) turns tracing on: spans go by OTLP over HTTP
	// to it (decision 0049; the stack's Tempo, http://observability_tempo:4318). Optional: empty = no tracing.
	OTLPEndpoint string `mapstructure:"OTEL_EXPORTER_OTLP_ENDPOINT"`
	// TraceSampleRatio (OTEL_TRACES_SAMPLER_ARG, 0 to 1) is the share of new traces kept; default
	// tracing.DefaultSampleRatio (0.1).
	TraceSampleRatio float64 `mapstructure:"OTEL_TRACES_SAMPLER_ARG"`
	// APIKeys (API_KEYS, "name:key,name:key") are the machine callers' keys
	// for middleware.APIKey, name → key. Optional; each key at least
	// MinAPIKeyLength bytes, names ≤ MaxAPIClientNameLength characters, names
	// and keys unique. Secrets: never logged.
	APIKeys map[string]string `mapstructure:"API_KEYS"`
	// LoginOTPTestAccounts (LOGIN_OTP_TEST_ACCOUNTS, "email:code,…") are the
	// accounts that sign in with a fixed login code and get no email (decision
	// 0023): QA, an app-store reviewer, monitoring. Optional; every email must
	// be a plain ASCII address under .test (testaccount.CheckEmail), every code
	// 6 digits, emails unique. The codes are secrets: never logged.
	LoginOTPTestAccounts testaccount.Accounts `mapstructure:"-"`
	// SecurityAlerts are the thresholds of the security alerts read from the
	// activity log (decision 0029), one SECURITY_ALERT_* key per rule written
	// "count/window" (20/10m); 0 turns a rule off. Optional, each defaults to
	// DefaultSecurityAlerts.
	SecurityAlerts SecurityAlerts `mapstructure:"-"`
}

// AlertThreshold is Count requests within Window; Count 0 = the rule is off.
type AlertThreshold struct {
	Count  int
	Window time.Duration
}

// SecurityAlerts is one AlertThreshold per security alert rule.
type SecurityAlerts struct {
	UnauthorizedPerIP          AlertThreshold // SECURITY_ALERT_UNAUTHORIZED_PER_IP: 401s from one IP
	LoginFailuresPerIdentifier AlertThreshold // SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER: failed logins on one account
	NotFoundPerUser            AlertThreshold // SECURITY_ALERT_NOT_FOUND_PER_USER: 404s on resource-by-id routes from one user
	AdminWritesPerUser         AlertThreshold // SECURITY_ALERT_ADMIN_WRITES_PER_USER: admin writes from one user
}

// DefaultSecurityAlerts are the SECURITY_ALERT_* values when unset.
var DefaultSecurityAlerts = SecurityAlerts{
	UnauthorizedPerIP:          AlertThreshold{Count: 20, Window: 10 * time.Minute},
	LoginFailuresPerIdentifier: AlertThreshold{Count: 10, Window: 15 * time.Minute},
	NotFoundPerUser:            AlertThreshold{Count: 50, Window: 10 * time.Minute},
	AdminWritesPerUser:         AlertThreshold{Count: 30, Window: 10 * time.Minute},
}

// MinSecurityAlertWindow / MaxSecurityAlertWindow bound a rule's window: not
// shorter than the worker's interval (a shorter one would miss requests
// between two runs), not longer than the cleanup worker keeps a claim
// (securityAlertKeep), past which a subject could alert twice in a window.
const (
	MinSecurityAlertWindow = time.Minute
	MaxSecurityAlertWindow = 24 * time.Hour
)

// keys maps each SECURITY_ALERT_* key to its field.
func (a *SecurityAlerts) keys() []struct {
	key string
	t   *AlertThreshold
} {
	return []struct {
		key string
		t   *AlertThreshold
	}{
		{"SECURITY_ALERT_UNAUTHORIZED_PER_IP", &a.UnauthorizedPerIP},
		{"SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER", &a.LoginFailuresPerIdentifier},
		{"SECURITY_ALERT_NOT_FOUND_PER_USER", &a.NotFoundPerUser},
		{"SECURITY_ALERT_ADMIN_WRITES_PER_USER", &a.AdminWritesPerUser},
	}
}

// parseAlertThreshold reads "count/window" (20/10m), or "0" for off.
func parseAlertThreshold(key, val string) (AlertThreshold, error) {
	if val == "0" {
		return AlertThreshold{}, nil
	}
	count, window, ok := strings.Cut(val, "/")
	if !ok {
		return AlertThreshold{}, fmt.Errorf("config: %s %q is not count/window (20/10m) or 0", key, val)
	}
	n, err := strconv.Atoi(count)
	if err != nil {
		return AlertThreshold{}, fmt.Errorf("config: %s %q: the count is not a number", key, val)
	}
	d, err := time.ParseDuration(window)
	if err != nil {
		return AlertThreshold{}, fmt.Errorf("config: %s %q: the window is not a duration (10m)", key, val)
	}
	return AlertThreshold{Count: n, Window: d}, nil
}

// MaxAPIClientNameLength is the longest API client name accepted, in
// characters: the activity log's api_client column (middleware
// apiClientMaxRunes) keeps that many, and two longer names could read the same
// there.
const MaxAPIClientNameLength = 100

// MinAPIKeyLength is the shortest API key accepted, in bytes (what an
// attacker has to guess; openssl rand -hex 32 gives 64).
const MinAPIKeyLength = 32

// DefaultActivityLogRetention is ACTIVITY_LOG_RETENTION when unset: 2 years.
const DefaultActivityLogRetention = 17520 * time.Hour

// DefaultMaxRequestBodyBytes is MAX_REQUEST_BODY_BYTES when unset: 1 MiB, far
// above any JSON:API document the API takes and the reverse proxy's usual
// default (nginx client_max_body_size 1m).
const DefaultMaxRequestBodyBytes int64 = 1 << 20

// MinRequestBodyBytes is the smallest MAX_REQUEST_BODY_BYTES accepted: below
// 1 KiB not even a login document fits, so a smaller value is a typo.
const MinRequestBodyBytes int64 = 1 << 10

// DefaultSMTPPort is SMTP_PORT when unset: submission with STARTTLS.
const DefaultSMTPPort = 587

// DefaultRefreshTokenDuration is REFRESH_TOKEN_DURATION when unset: 7 days.
const DefaultRefreshTokenDuration = 7 * 24 * time.Hour

// DefaultUntrustedSessionDuration is UNTRUSTED_SESSION_DURATION when unset: 7
// days.
const DefaultUntrustedSessionDuration = 7 * 24 * time.Hour

// LOG_FORMAT / LOG_LEVEL when unset.
const (
	DefaultLogFormat = logging.FormatText
	DefaultLogLevel  = "info"
)

// LoadConfig reads configuration from a .env file at path (if present) and
// falls back to OS environment variables. A missing .env file is not an
// error; an invalid value for a typed field (duration/bool), or a file that
// exists but can't be read/parsed, is.
func LoadConfig(path string) (Config, error) {
	v := viper.New()

	envFile := filepath.Join(path, ".env")
	if _, statErr := os.Stat(envFile); statErr == nil {
		v.SetConfigFile(envFile)
		v.SetConfigType("env")

		if err := v.ReadInConfig(); err != nil {
			return Config{}, fmt.Errorf("config.LoadConfig() (ReadInConfig): %w", err)
		}
	} else {
		slog.Warn("no .env file found, using environment variables only")
	}

	v.AutomaticEnv()

	accessTokenDuration, err := getDurationEnv(v, "ACCESS_TOKEN_DURATION")
	if err != nil {
		return Config{}, err
	}

	refreshTokenDuration, err := getDurationEnv(v, "REFRESH_TOKEN_DURATION")
	if err != nil {
		return Config{}, err
	}
	if refreshTokenDuration == 0 {
		refreshTokenDuration = DefaultRefreshTokenDuration
	}

	untrustedSessionDuration, err := getDurationEnv(v, "UNTRUSTED_SESSION_DURATION")
	if err != nil {
		return Config{}, err
	}
	if untrustedSessionDuration == 0 {
		untrustedSessionDuration = DefaultUntrustedSessionDuration
	}

	cookieSecure, err := getBoolEnv(v, "COOKIE_SECURE", true)
	if err != nil {
		return Config{}, err
	}

	smtpPort, err := getIntEnv(v, "SMTP_PORT", DefaultSMTPPort)
	if err != nil {
		return Config{}, err
	}

	maxRequestBodyBytes, err := getInt64Env(v, "MAX_REQUEST_BODY_BYTES", DefaultMaxRequestBodyBytes)
	if err != nil {
		return Config{}, err
	}

	traceSampleRatio, err := getFloatEnv(v, "OTEL_TRACES_SAMPLER_ARG", tracing.DefaultSampleRatio)
	if err != nil {
		return Config{}, err
	}

	apiKeys, err := parseAPIKeys(getListEnv(v, "API_KEYS"))
	if err != nil {
		return Config{}, err
	}

	testAccounts, err := testaccount.Parse(getListEnv(v, "LOGIN_OTP_TEST_ACCOUNTS"))
	if err != nil {
		return Config{}, err
	}

	// Unset is the default; an explicit 0 keeps the log forever.
	activityLogRetention := DefaultActivityLogRetention
	if v.GetString("ACTIVITY_LOG_RETENTION") != "" {
		if activityLogRetention, err = getDurationEnv(v, "ACTIVITY_LOG_RETENTION"); err != nil {
			return Config{}, err
		}
	}

	securityAlerts := DefaultSecurityAlerts
	for _, k := range securityAlerts.keys() {
		if val := v.GetString(k.key); val != "" {
			if *k.t, err = parseAlertThreshold(k.key, val); err != nil {
				return Config{}, err
			}
		}
	}

	config := Config{
		Environment:              v.GetString("ENVIRONMENT"),
		ServerAddress:            v.GetString("SERVER_ADDRESS"),
		DBSource:                 v.GetString("DB_SOURCE"),
		AccessTokenDuration:      accessTokenDuration,
		RefreshTokenDuration:     refreshTokenDuration,
		UntrustedSessionDuration: untrustedSessionDuration,
		TokenIssuer:              v.GetString("TOKEN_ISSUER"),
		ClientID:                 v.GetString("CLIENT_ID"),
		ECPrivateKeyPath:         v.GetString("EC_PRIVATE_KEY_PATH"),
		ECPublicKeyPath:          v.GetString("EC_PUBLIC_KEY_PATH"),
		ECPublicKeyPathsPrevious: getListEnv(v, "EC_PUBLIC_KEY_PATHS_PREVIOUS"),
		CookieSecure:             cookieSecure,
		CookieDomain:             v.GetString("COOKIE_DOMAIN"),
		LogFormat:                getStringEnv(v, "LOG_FORMAT", DefaultLogFormat),
		LogLevel:                 getStringEnv(v, "LOG_LEVEL", DefaultLogLevel),
		TrustedProxies:           getListEnv(v, "TRUSTED_PROXIES"),
		AllowedOrigins:           getListEnv(v, "ALLOWED_ORIGINS"),
		SMTPHost:                 v.GetString("SMTP_HOST"),
		SMTPPort:                 smtpPort,
		SMTPUsername:             v.GetString("SMTP_USERNAME"),
		SMTPPassword:             v.GetString("SMTP_PASSWORD"),
		SMTPFrom:                 v.GetString("SMTP_FROM"),
		AppBaseURL:               v.GetString("APP_BASE_URL"),
		ActivityLogRetention:     activityLogRetention,
		MaxRequestBodyBytes:      maxRequestBodyBytes,
		TelegramBotToken:         v.GetString("TELEGRAM_BOT_TOKEN"),
		TelegramChatID:           v.GetString("TELEGRAM_CHAT_ID"),
		RedisURL:                 v.GetString("REDIS_URL"),
		MetricsAddress:           strings.TrimSpace(v.GetString("METRICS_ADDRESS")),
		OTLPEndpoint:             strings.TrimSpace(v.GetString("OTEL_EXPORTER_OTLP_ENDPOINT")),
		TraceSampleRatio:         traceSampleRatio,
		APIKeys:                  apiKeys,
		LoginOTPTestAccounts:     testAccounts,
		SecurityAlerts:           securityAlerts,
	}

	if err = config.Validate(); err != nil {
		return Config{}, err
	}
	for i, proxy := range config.TrustedProxies {
		if platformconstant.IsNoTrustedProxies(proxy) {
			config.TrustedProxies[i] = platformconstant.NoTrustedProxies
		}
	}
	for i, origin := range config.AllowedOrigins {
		if platformconstant.IsNoBrowserOrigins(origin) {
			config.AllowedOrigins[i] = platformconstant.NoBrowserOrigins
			continue
		}
		config.AllowedOrigins[i], _ = NormalizeOrigin(origin) // Validate checked every entry
	}

	return config, nil
}

func getStringEnv(v *viper.Viper, key, defaultVal string) string {
	if val := v.GetString(key); val != "" {
		return val
	}
	return defaultVal
}

// getListEnv reads a comma-separated env var, trimming each entry and dropping
// empty ones; unset is nil.
func getListEnv(v *viper.Viper, key string) []string {
	var out []string
	for _, item := range strings.Split(v.GetString(key), ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func getDurationEnv(v *viper.Viper, key string) (time.Duration, error) {
	val := v.GetString(key)
	if val == "" {
		return 0, nil
	}

	d, err := time.ParseDuration(val)
	if err != nil {
		return 0, fmt.Errorf("config: invalid value for env %s: %q: %w", key, val, err)
	}

	return d, nil
}

// getIntEnv reads an integer env var, returning defaultVal when unset.
func getIntEnv(v *viper.Viper, key string, defaultVal int) (int, error) {
	val := v.GetString(key)
	if val == "" {
		return defaultVal, nil
	}

	n, err := strconv.Atoi(val)
	if err != nil {
		return 0, fmt.Errorf("config: invalid value for env %s: %q: %w", key, val, err)
	}

	return n, nil
}

// getInt64Env is getIntEnv for a value that may not fit a 32-bit int (a
// size in bytes).
// getFloatEnv reads a number env var, returning defaultVal when unset.
func getFloatEnv(v *viper.Viper, key string, defaultVal float64) (float64, error) {
	val := strings.TrimSpace(v.GetString(key))
	if val == "" {
		return defaultVal, nil
	}
	n, err := strconv.ParseFloat(val, 64)
	if err != nil {
		return 0, fmt.Errorf("config: invalid value for env %s: %q: want a number", key, val)
	}
	return n, nil
}

// checkOTLPEndpoint accepts http(s)://host[:port] with nothing else: no user or password (a credential goes in
// OTEL_EXPORTER_OTLP_HEADERS, which no log prints), no path (the exporter adds /v1/traces), no query or fragment.
// The value is not echoed: a mistyped one could hold a credential.
func checkOTLPEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("config: OTEL_EXPORTER_OTLP_ENDPOINT must be http(s)://host[:port], with no user, path, query or fragment")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return errors.New("config: OTEL_EXPORTER_OTLP_ENDPOINT has an invalid port")
		}
	}
	return nil
}

func getInt64Env(v *viper.Viper, key string, defaultVal int64) (int64, error) {
	val := v.GetString(key)
	if val == "" {
		return defaultVal, nil
	}

	n, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("config: invalid value for env %s: %q: %w", key, val, err)
	}

	return n, nil
}

// getBoolEnv reads a boolean env var, returning defaultVal when unset (a
// bool's zero value, false, isn't always the wanted default).
func getBoolEnv(v *viper.Viper, key string, defaultVal bool) (bool, error) {
	val := v.GetString(key)
	if val == "" {
		return defaultVal, nil
	}

	b, err := strconv.ParseBool(val)
	if err != nil {
		return false, fmt.Errorf("config: invalid value for env %s: %q: %w", key, val, err)
	}

	return b, nil
}

// Validate enforces every required field. Optional knobs
// (REFRESH_TOKEN_DURATION, UNTRUSTED_SESSION_DURATION, COOKIE_*, LOG_*)
// get their defaults in LoadConfig, which also normalises ALLOWED_ORIGINS and
// TRUSTED_PROXIES after this check. Outside development (decision 0021,
// amended 2026-12-31) ALLOWED_ORIGINS is required (the front end's origins, or
// "none" alone for a service without browser callers), TRUSTED_PROXIES too
// (the reverse proxy's address, or "none" alone when clients connect
// directly), and COOKIE_SECURE=false is refused;
// LOG_FORMAT / LOG_LEVEL must still be values logging accepts, and each
// TRUSTED_PROXIES entry but none an IP or a CIDR.
func (c Config) Validate() error {
	required := []struct {
		key   string
		empty bool
	}{
		{"ENVIRONMENT", c.Environment == ""},
		{"SERVER_ADDRESS", c.ServerAddress == ""},
		{"DB_SOURCE", c.DBSource == ""},
		{"ACCESS_TOKEN_DURATION", c.AccessTokenDuration == 0},
		{"TOKEN_ISSUER", c.TokenIssuer == ""},
		{"CLIENT_ID", c.ClientID == ""},
		{"EC_PRIVATE_KEY_PATH", c.ECPrivateKeyPath == ""},
		{"EC_PUBLIC_KEY_PATH", c.ECPublicKeyPath == ""},
		{"APP_BASE_URL", c.AppBaseURL == ""},
		{"SMTP_HOST", c.SMTPHost == "" && c.Environment != EnvironmentDevelopment},
		// Needed whenever emails really go out: outside development, or in
		// development with an SMTP host (main then picks the SMTP mailer, and
		// every send would fail without a sender).
		{"SMTP_FROM", c.SMTPFrom == "" && (c.Environment != EnvironmentDevelopment || c.SMTPHost != "")},
	}

	var errs []error
	for _, r := range required {
		if r.empty {
			errs = append(errs, fmt.Errorf("%s is required", r.key))
		}
	}
	if err := logging.Check(c.LogFormat, c.LogLevel); err != nil {
		errs = append(errs, fmt.Errorf("LOG_FORMAT / LOG_LEVEL: %w", err))
	}
	errs = append(errs, c.checkTrustedProxies()...)
	if !c.CookieSecure && c.Environment != EnvironmentDevelopment {
		errs = append(errs, errors.New("config: COOKIE_SECURE=false is refused outside development: the session "+
			"cookies would also be sent over plain HTTP, where anyone on the network can read them"))
	}
	if c.AppBaseURL != "" && !validBaseURL(c.AppBaseURL) {
		errs = append(errs, fmt.Errorf("config: APP_BASE_URL %q is not an http(s) URL without a trailing / (https://app.example.com)", c.AppBaseURL))
	}
	if c.SMTPFrom != "" {
		if _, err := mail.ParseAddress(c.SMTPFrom); err != nil {
			errs = append(errs, fmt.Errorf("config: SMTP_FROM %q is not an email address: %w", c.SMTPFrom, err))
		}
	}
	if c.RedisURL != "" {
		if _, err := redis.ParseURL(c.RedisURL); err != nil {
			errs = append(errs, fmt.Errorf("config: invalid REDIS_URL: %s", redactURLError(err)))
		}
	}
	if c.MetricsAddress != "" {
		if err := checkListenAddress(c.MetricsAddress); err != nil {
			errs = append(errs, fmt.Errorf("config: METRICS_ADDRESS %q: %w", c.MetricsAddress, err))
		} else if c.ServerAddress != "" && samePort(c.MetricsAddress, c.ServerAddress) {
			errs = append(errs, fmt.Errorf("config: METRICS_ADDRESS %q must not use SERVER_ADDRESS's port: the metrics have no auth and the API's port is behind the reverse proxy", c.MetricsAddress))
		}
	}
	if c.OTLPEndpoint != "" {
		if err := checkOTLPEndpoint(c.OTLPEndpoint); err != nil {
			errs = append(errs, err)
		}
	}
	if c.TraceSampleRatio < 0 || c.TraceSampleRatio > 1 || math.IsNaN(c.TraceSampleRatio) {
		errs = append(errs, fmt.Errorf("config: OTEL_TRACES_SAMPLER_ARG %v must be between 0 and 1", c.TraceSampleRatio))
	}
	if (c.TelegramBotToken == "") != (c.TelegramChatID == "") {
		errs = append(errs, errors.New("config: TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID go together"))
	}
	// A negative token lifetime parses ("-15m") and would sign tokens that are
	// born expired: every login would fail one request later. 0 is caught
	// above (access) or replaced by the default in LoadConfig (the others).
	for _, d := range []struct {
		key string
		val time.Duration
	}{
		{"ACCESS_TOKEN_DURATION", c.AccessTokenDuration},
		{"REFRESH_TOKEN_DURATION", c.RefreshTokenDuration},
		{"UNTRUSTED_SESSION_DURATION", c.UntrustedSessionDuration},
	} {
		if d.val < 0 {
			errs = append(errs, fmt.Errorf("config: %s %s is negative", d.key, d.val))
		}
	}
	if c.ActivityLogRetention < 0 {
		errs = append(errs, fmt.Errorf("config: ACTIVITY_LOG_RETENTION %s is negative (0 keeps the log forever)", c.ActivityLogRetention))
	}
	if c.MaxRequestBodyBytes < MinRequestBodyBytes {
		errs = append(errs, fmt.Errorf("config: MAX_REQUEST_BODY_BYTES %d is below %d bytes (1 KiB)", c.MaxRequestBodyBytes, MinRequestBodyBytes))
	}
	if c.SMTPPort < 1 || c.SMTPPort > 65535 {
		errs = append(errs, fmt.Errorf("config: SMTP_PORT %d is not a port", c.SMTPPort))
	}
	errs = append(errs, c.checkAllowedOrigins()...)
	errs = append(errs, c.checkSecurityAlerts()...)
	return errors.Join(errs...)
}

// checkSecurityAlerts: a rule that is on has a positive count and a window
// between MinSecurityAlertWindow and MaxSecurityAlertWindow; one that is off
// (count 0) has no window.
func (c Config) checkSecurityAlerts() []error {
	var errs []error
	for _, k := range c.SecurityAlerts.keys() {
		t := *k.t
		switch {
		case t.Count == 0 && t.Window == 0:
		case t.Count <= 0:
			errs = append(errs, fmt.Errorf("config: %s count %d must be positive (0 alone turns the rule off)", k.key, t.Count))
		case t.Window < MinSecurityAlertWindow || t.Window > MaxSecurityAlertWindow:
			errs = append(errs, fmt.Errorf("config: %s window %s must be between %s and %s", k.key, t.Window,
				MinSecurityAlertWindow, MaxSecurityAlertWindow))
		}
	}
	return errs
}

// checkTrustedProxies: required outside development (empty there would let a
// production behind a proxy forget it, so every client shares the proxy's IP
// and one bucket of every per-IP limit, with nothing in the log); "none" stands
// alone; every other entry is an IP or a CIDR.
func (c Config) checkTrustedProxies() []error {
	if len(c.TrustedProxies) == 0 {
		if c.Environment == EnvironmentDevelopment {
			return nil
		}
		return []error{errors.New("config: TRUSTED_PROXIES is required outside development: the reverse proxy's " +
			"address the requests arrive from (the client_ip of the access log behind it), or none when clients " +
			"connect directly")}
	}
	var errs []error
	nones, proxies := 0, 0
	for _, proxy := range c.TrustedProxies {
		if platformconstant.IsNoTrustedProxies(proxy) {
			nones++
			continue
		}
		proxies++
		if !validProxy(proxy) {
			errs = append(errs, fmt.Errorf("TRUSTED_PROXIES: %q is not an IP or a CIDR", proxy))
		}
	}
	switch {
	case nones > 0 && proxies > 0:
		errs = append(errs, errors.New("config: TRUSTED_PROXIES none can't be combined with proxies"))
	case nones > 1:
		errs = append(errs, errors.New("config: TRUSTED_PROXIES none is listed more than once: write it once"))
	}
	return errs
}

// checkAllowedOrigins: required outside development (empty there would turn
// CORS and the origin guard off in production with only a warning); "none"
// stands alone; every other entry is an origin.
func (c Config) checkAllowedOrigins() []error {
	if len(c.AllowedOrigins) == 0 {
		if c.Environment == EnvironmentDevelopment {
			return nil
		}
		return []error{errors.New("config: ALLOWED_ORIGINS is required outside development: the front end's origins " +
			"(https://app.example.com), or none for a service without browser callers")}
	}
	var errs []error
	nones, origins := 0, 0
	for _, origin := range c.AllowedOrigins {
		if platformconstant.IsNoBrowserOrigins(origin) {
			nones++
			continue
		}
		origins++
		if _, err := NormalizeOrigin(origin); err != nil {
			errs = append(errs, err)
		}
	}
	switch {
	case nones > 0 && origins > 0:
		errs = append(errs, errors.New("config: ALLOWED_ORIGINS none can't be combined with origins"))
	case nones > 1:
		errs = append(errs, errors.New("config: ALLOWED_ORIGINS none is listed more than once: write it once"))
	}
	return errs
}

// originSchemes are the schemes an ALLOWED_ORIGINS entry may have: the web,
// plus the WebView schemes of the hybrid app frameworks (Capacitor, Ionic).
// Another framework's scheme is added here on purpose; anything else
// (ftp, file, data, ...) is refused.
var originSchemes = map[string]bool{"http": true, "https": true, "capacitor": true, "ionic": true}

// NormalizeOrigin checks that s is an origin, scheme://host[:port] with
// nothing after the host but an optional /, and returns it lowercased without
// the trailing /. The scheme is one of originSchemes: http, https, or a
// hybrid app's own scheme (capacitor://localhost, ionic://localhost: a
// WebView app on iOS can't serve itself over http(s)). "*" is refused: the
// API sends credentials, which a wildcard origin can't carry. So is a colon
// with no port after it, which no browser's Origin carries.
func NormalizeOrigin(s string) (string, error) {
	notOrigin := fmt.Errorf("config: ALLOWED_ORIGINS entry %q is not an origin (scheme://host[:port])", s)
	u, err := url.Parse(s)
	if err != nil {
		return "", notOrigin
	}
	scheme := strings.ToLower(u.Scheme)
	if !originSchemes[scheme] || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.Contains(s, "#") || u.Opaque != "" {
		return "", notOrigin
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

// parseAPIKeys reads API_KEYS entries ("name:key"). An error names the entry
// by its position only, never by a field: an entry written the wrong way round
// (key:name) holds the key in the name field, and the error goes to the log.
func parseAPIKeys(entries []string) (map[string]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	keys := make(map[string]string, len(entries))
	entryOf := make(map[string]int, len(entries))    // name → its entry number
	keyEntryOf := make(map[string]int, len(entries)) // key → its entry number (compared, never printed)
	var errs []error
	for i, entry := range entries {
		name, key, ok := strings.Cut(entry, ":")
		name, key = strings.TrimSpace(name), strings.TrimSpace(key)
		switch {
		case !ok || name == "" || key == "":
			errs = append(errs, fmt.Errorf("config: API_KEYS entry %d is not name:key", i+1))
		case utf8.RuneCountInString(name) > MaxAPIClientNameLength:
			errs = append(errs, fmt.Errorf("config: API_KEYS entry %d has a name longer than %d characters", i+1, MaxAPIClientNameLength))
		case len(key) < MinAPIKeyLength:
			errs = append(errs, fmt.Errorf("config: API_KEYS entry %d has a key shorter than %d bytes", i+1, MinAPIKeyLength))
		case entryOf[name] != 0:
			errs = append(errs, fmt.Errorf("config: API_KEYS entry %d repeats the name of entry %d", i+1, entryOf[name]))
		case keyEntryOf[key] != 0:
			// one key, two names: which name a request gets would depend on
			// map order, so the access log could name the wrong client
			errs = append(errs, fmt.Errorf("config: API_KEYS entry %d repeats the key of entry %d", i+1, keyEntryOf[key]))
		default:
			keys[name] = key
			entryOf[name] = i + 1
			keyEntryOf[key] = i + 1
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return keys, nil
}

// redactURLError is err's text without the URL a *url.Error quotes (a
// REDIS_URL can carry a password); other errors are kept as they are.
func redactURLError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

// EnvironmentDevelopment is the ENVIRONMENT of a developer's machine: the
// SMTP settings are optional there (emails are logged).
const EnvironmentDevelopment = "development"

// validBaseURL reports whether s is an absolute http(s) URL with a host, no
// query, fragment or user info, and no trailing / (links are s + "/path").
func validBaseURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.HasSuffix(s, "/")
}

// validProxy reports whether s is an IP or a CIDR, the forms gin's
// SetTrustedProxies accepts.
func validProxy(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(s)
	return err == nil
}

// checkListenAddress accepts host:port with a port 1–65535 (the host may be empty: every interface of the
// container).
func checkListenAddress(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("must be host:port, e.g. :9091")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("the port must be a number from 1 to 65535")
	}
	return nil
}

// samePort says whether two host:port addresses name the same port (a bad one never matches).
func samePort(a, b string) bool {
	_, pa, errA := net.SplitHostPort(a)
	_, pb, errB := net.SplitHostPort(b)
	return errA == nil && errB == nil && pa == pb
}
