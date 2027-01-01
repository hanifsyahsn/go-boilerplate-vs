package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
)

var validEnv = map[string]string{
	"ENVIRONMENT":            "test",
	"SERVER_ADDRESS":         ":8080",
	"DB_SOURCE":              "postgres://u:p@localhost:5432/db?sslmode=disable",
	"ACCESS_TOKEN_DURATION":  "15m",
	"REFRESH_TOKEN_DURATION": "168h",
	"TOKEN_ISSUER":           "issuer",
	"CLIENT_ID":              "client",
	"EC_PRIVATE_KEY_PATH":    "private.pem",
	"EC_PUBLIC_KEY_PATH":     "public.pem",
	"APP_BASE_URL":           "https://app.example.com",
	"SMTP_HOST":              "smtp.example.com",
	"SMTP_FROM":              "App <no-reply@example.com>",
	"ALLOWED_ORIGINS":        "https://app.example.com",
	"TRUSTED_PROXIES":        "172.18.0.1",
	"COOKIE_SECURE":          "",
}

func TestLoadConfig_Env_U(t *testing.T) {
	testCases := []struct {
		name     string
		override map[string]string
		wantErr  string
		wantNot  string // must not appear in the error
		// wantExactErr is the whole error text: nothing said twice, nothing else
		wantExactErr string
		wantCheck    func(t *testing.T, c Config)
	}{
		{
			name: "every required var set: defaults applied to the optional ones",
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "test", c.Environment)
				require.Equal(t, 15*time.Minute, c.AccessTokenDuration)
				require.Equal(t, 168*time.Hour, c.RefreshTokenDuration)
				require.Equal(t, 7*24*time.Hour, c.UntrustedSessionDuration)
				require.True(t, c.CookieSecure)
				require.Empty(t, c.CookieDomain)
				require.Equal(t, "text", c.LogFormat)
				require.Equal(t, "info", c.LogLevel)
				require.Equal(t, []string{"172.18.0.1"}, c.TrustedProxies)
				require.Equal(t, []string{"https://app.example.com"}, c.AllowedOrigins)
				require.Empty(t, c.APIKeys, "no API key by default")
				require.Empty(t, c.ECPublicKeyPathsPrevious, "no previous JWT key by default")
				require.Equal(t, 587, c.SMTPPort, "SMTP submission port by default")
				require.Equal(t, "https://app.example.com", c.AppBaseURL)
				require.Equal(t, 17520*time.Hour, c.ActivityLogRetention, "the activity log is kept 2 years by default")
				require.Equal(t, int64(1<<20), c.MaxRequestBodyBytes, "request bodies are capped at 1 MiB by default")
				require.Equal(t, SecurityAlerts{
					UnauthorizedPerIP:          AlertThreshold{Count: 20, Window: 10 * time.Minute},
					LoginFailuresPerIdentifier: AlertThreshold{Count: 10, Window: 15 * time.Minute},
					NotFoundPerUser:            AlertThreshold{Count: 50, Window: 10 * time.Minute},
					AdminWritesPerUser:         AlertThreshold{Count: 30, Window: 10 * time.Minute},
				}, c.SecurityAlerts, "every security alert rule is on by default with the decision's thresholds")
			},
		},
		{
			name: "every security alert threshold read as count/window",
			override: map[string]string{"SECURITY_ALERT_UNAUTHORIZED_PER_IP": "100/5m", "SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER": "3/1h",
				"SECURITY_ALERT_NOT_FOUND_PER_USER": "7/1m", "SECURITY_ALERT_ADMIN_WRITES_PER_USER": "1/24h"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, SecurityAlerts{
					UnauthorizedPerIP:          AlertThreshold{Count: 100, Window: 5 * time.Minute},
					LoginFailuresPerIdentifier: AlertThreshold{Count: 3, Window: time.Hour},
					NotFoundPerUser:            AlertThreshold{Count: 7, Window: time.Minute},
					AdminWritesPerUser:         AlertThreshold{Count: 1, Window: 24 * time.Hour},
				}, c.SecurityAlerts)
			},
		},
		{
			name:     "a security alert rule set to 0 is off, the others keep their defaults",
			override: map[string]string{"SECURITY_ALERT_ADMIN_WRITES_PER_USER": "0"},
			wantCheck: func(t *testing.T, c Config) {
				require.Zero(t, c.SecurityAlerts.AdminWritesPerUser)
				require.Equal(t, AlertThreshold{Count: 20, Window: 10 * time.Minute}, c.SecurityAlerts.UnauthorizedPerIP)
			},
		},
		{
			name:     "an activity log retention read",
			override: map[string]string{"ACTIVITY_LOG_RETENTION": "720h"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, 720*time.Hour, c.ActivityLogRetention)
			},
		},
		{
			name:     "an activity log retention of 0 keeps the log forever",
			override: map[string]string{"ACTIVITY_LOG_RETENTION": "0"},
			wantCheck: func(t *testing.T, c Config) {
				require.Zero(t, c.ActivityLogRetention)
			},
		},
		{
			name:     "telegram settings read as a pair",
			override: map[string]string{"TELEGRAM_BOT_TOKEN": "123:abc", "TELEGRAM_CHAT_ID": "-100"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "123:abc", c.TelegramBotToken)
				require.Equal(t, "-100", c.TelegramChatID)
			},
		},
		{name: "a telegram token without a chat", override: map[string]string{"TELEGRAM_BOT_TOKEN": "123:abc"},
			wantErr: "config: TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID go together"},
		{name: "a telegram chat without a token", override: map[string]string{"TELEGRAM_CHAT_ID": "-100"},
			wantErr: "config: TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID go together"},
		{
			name:     "a Redis URL read",
			override: map[string]string{"REDIS_URL": "rediss://:s3cret@redis.example.com:6380/0"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "rediss://:s3cret@redis.example.com:6380/0", c.RedisURL)
			},
		},
		{name: "no metrics listener by default", wantCheck: func(t *testing.T, c Config) { require.Empty(t, c.MetricsAddress) }},
		{name: "a metrics address read, trimmed", override: map[string]string{"METRICS_ADDRESS": " :9091 "},
			wantCheck: func(t *testing.T, c Config) { require.Equal(t, ":9091", c.MetricsAddress) }},
		{name: "a metrics address with a host read", override: map[string]string{"METRICS_ADDRESS": "127.0.0.1:9091"},
			wantCheck: func(t *testing.T, c Config) { require.Equal(t, "127.0.0.1:9091", c.MetricsAddress) }},
		{name: "a metrics address without a port is refused", override: map[string]string{"METRICS_ADDRESS": "9091"},
			wantErr: `config: METRICS_ADDRESS "9091": must be host:port, e.g. :9091`},
		{name: "a metrics port out of range is refused", override: map[string]string{"METRICS_ADDRESS": ":70000"},
			wantErr: `config: METRICS_ADDRESS ":70000": the port must be a number from 1 to 65535`},
		{name: "a metrics address on the API's port is refused (no auth, the API's port is proxied)",
			override: map[string]string{"METRICS_ADDRESS": "0.0.0.0:8080"}, wantErr: `config: METRICS_ADDRESS "0.0.0.0:8080" must not use SERVER_ADDRESS's port`},
		{name: "a Redis URL with another scheme is refused", override: map[string]string{"REDIS_URL": "http://redis.example.com"},
			wantErr: "config: invalid REDIS_URL: redis: invalid URL scheme: http"},
		{name: "a Redis URL that doesn't parse is refused without echoing it (it can hold a password)",
			override: map[string]string{"REDIS_URL": "redis://:pa%zzss@host"}, wantErr: "config: invalid REDIS_URL",
			wantNot: "pa%zzss"},
		{
			name:     "login OTP test accounts read as email to fixed code",
			override: map[string]string{"LOGIN_OTP_TEST_ACCOUNTS": "qa@app.test:482913, reviewer@app.test:105577"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, 2, c.LoginOTPTestAccounts.Len())
				code, ok := c.LoginOTPTestAccounts.Code("QA@app.test")
				require.True(t, ok)
				require.Equal(t, "482913", code)
			},
		},
		{name: "no login OTP test accounts by default",
			wantCheck: func(t *testing.T, c Config) { require.Zero(t, c.LoginOTPTestAccounts.Len()) }},
		{name: "a real user's email as a test account is refused, without echoing the code: the start fails",
			override: map[string]string{"LOGIN_OTP_TEST_ACCOUNTS": "director@example.com:123456"},
			wantErr:  "config: LOGIN_OTP_TEST_ACCOUNTS entry 1: the email is not under the .test domain", wantNot: "123456"},
		{name: "a test account code that isn't 6 digits is refused without echoing it",
			override: map[string]string{"LOGIN_OTP_TEST_ACCOUNTS": "qa@app.test:12345"},
			wantErr:  "config: LOGIN_OTP_TEST_ACCOUNTS entry 1: the code is not 6 digits", wantNot: "12345"},
		{
			name:     "API keys read as name to key",
			override: map[string]string{"API_KEYS": " billing:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb , reporting:rrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, map[string]string{"billing": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "reporting": "rrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr"}, c.APIKeys)
			},
		},
		{name: "an API key entry without a name is refused", override: map[string]string{"API_KEYS": ":bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			wantErr: "config: API_KEYS entry 1 is not name:key", wantNot: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		{name: "an API key entry without a colon is refused", override: map[string]string{"API_KEYS": "billing"},
			wantErr: "config: API_KEYS entry 1 is not name:key"},
		{name: "a short API key is refused without echoing it", override: map[string]string{"API_KEYS": "billing:shortsecret"},
			wantErr: "config: API_KEYS entry 1 has a key shorter than 32 bytes", wantNot: "shortsecret"},
		{name: "an API client name used twice is refused, naming the entries", override: map[string]string{"API_KEYS": "billing:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb,billing:rrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr"},
			wantErr: "config: API_KEYS entry 2 repeats the name of entry 1", wantNot: "rrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr"},
		{name: "a key written before its name (key:name): the error doesn't echo the key",
			override: map[string]string{"API_KEYS": "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk:billing"},
			wantErr:  "config: API_KEYS entry 1 has a key shorter than 32 bytes", wantNot: "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"},
		{name: "the same key under two names is refused without echoing it (the client name would depend on map order)",
			override: map[string]string{"API_KEYS": "billing:kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk,reporting:kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"},
			wantErr:  "config: API_KEYS entry 2 repeats the key of entry 1", wantNot: "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"},
		{name: "an API client name over 100 characters is refused without echoing it (the activity log keeps 100)",
			override: map[string]string{"API_KEYS": strings.Repeat("n", 101) + ":kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"},
			wantErr:  "config: API_KEYS entry 1 has a name longer than 100 characters", wantNot: strings.Repeat("n", 101)},
		{name: "an API client name of 100 characters (multibyte) passes",
			override:  map[string]string{"API_KEYS": strings.Repeat("ß", 100) + ":kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"},
			wantCheck: func(t *testing.T, c Config) { require.Contains(t, c.APIKeys, strings.Repeat("ß", 100)) }},
		{name: "the key length is counted in bytes: 17 two-byte letters (34 bytes) pass",
			override:  map[string]string{"API_KEYS": "billing:ééééééééééééééééé"},
			wantCheck: func(t *testing.T, c Config) { require.Len(t, c.APIKeys["billing"], 34) }},
		{name: "the same key written before two names: the error doesn't echo the key",
			override: map[string]string{"API_KEYS": "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk:billing-client-name-of-32-chars-x,kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk:reporting-client-name-of-32-chars"},
			wantErr:  "config: API_KEYS entry 2 repeats the name of entry 1", wantNot: "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"},
		{name: "a security alert threshold without a window is refused", override: map[string]string{"SECURITY_ALERT_UNAUTHORIZED_PER_IP": "20"},
			wantErr: `config: SECURITY_ALERT_UNAUTHORIZED_PER_IP "20" is not count/window (20/10m) or 0`},
		{name: "a security alert count that isn't a number is refused", override: map[string]string{"SECURITY_ALERT_NOT_FOUND_PER_USER": "many/10m"},
			wantErr: `config: SECURITY_ALERT_NOT_FOUND_PER_USER "many/10m": the count is not a number`},
		{name: "a security alert window that isn't a duration is refused", override: map[string]string{"SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER": "10/soon"},
			wantErr: `config: SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER "10/soon": the window is not a duration (10m)`},
		{name: "a security alert count of 0 with a window is refused (0 alone turns it off)", override: map[string]string{"SECURITY_ALERT_ADMIN_WRITES_PER_USER": "0/10m"},
			wantErr: "config: SECURITY_ALERT_ADMIN_WRITES_PER_USER count 0 must be positive (0 alone turns the rule off)"},
		{name: "a negative security alert count is refused", override: map[string]string{"SECURITY_ALERT_ADMIN_WRITES_PER_USER": "-1/10m"},
			wantErr: "config: SECURITY_ALERT_ADMIN_WRITES_PER_USER count -1 must be positive"},
		{name: "a security alert window shorter than the worker's 1-minute run is refused", override: map[string]string{"SECURITY_ALERT_UNAUTHORIZED_PER_IP": "20/30s"},
			wantErr: "config: SECURITY_ALERT_UNAUTHORIZED_PER_IP window 30s must be between 1m0s and 24h0m0s"},
		{name: "a security alert window longer than a claim is kept (24 h) is refused", override: map[string]string{"SECURITY_ALERT_UNAUTHORIZED_PER_IP": "20/25h"},
			wantErr: "config: SECURITY_ALERT_UNAUTHORIZED_PER_IP window 25h0m0s must be between 1m0s and 24h0m0s"},
		{
			name:     "a request body limit read in bytes, past what a 32-bit int holds",
			override: map[string]string{"MAX_REQUEST_BODY_BYTES": "5368709120"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, int64(5<<30), c.MaxRequestBodyBytes)
			},
		},
		{
			name:     "a request body limit of exactly 1 KiB is the smallest accepted",
			override: map[string]string{"MAX_REQUEST_BODY_BYTES": "1024"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, int64(1024), c.MaxRequestBodyBytes)
			},
		},
		{name: "a request body limit below 1 KiB is refused (a typo, not even a login fits)", override: map[string]string{"MAX_REQUEST_BODY_BYTES": "1023"},
			wantErr: "config: MAX_REQUEST_BODY_BYTES 1023 is below 1024 bytes (1 KiB)"},
		{name: "a request body limit of 0 is refused, not read as no limit", override: map[string]string{"MAX_REQUEST_BODY_BYTES": "0"},
			wantErr: "config: MAX_REQUEST_BODY_BYTES 0 is below 1024 bytes"},
		{name: "a request body limit written with a unit is refused (bytes only)", override: map[string]string{"MAX_REQUEST_BODY_BYTES": "1MB"},
			wantErr: `config: invalid value for env MAX_REQUEST_BODY_BYTES: "1MB"`},
		{name: "a negative activity log retention", override: map[string]string{"ACTIVITY_LOG_RETENTION": "-1h"}, wantErr: "ACTIVITY_LOG_RETENTION -1h0m0s is negative"},
		{name: "an activity log retention that isn't a duration", override: map[string]string{"ACTIVITY_LOG_RETENTION": "forever"}, wantErr: "ACTIVITY_LOG_RETENTION"},
		{
			name: "SMTP settings read",
			override: map[string]string{"SMTP_PORT": "465", "SMTP_USERNAME": "mailer", "SMTP_PASSWORD": "secret",
				"SMTP_FROM": "no-reply@example.com"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "smtp.example.com", c.SMTPHost)
				require.Equal(t, 465, c.SMTPPort)
				require.Equal(t, "mailer", c.SMTPUsername)
				require.Equal(t, "secret", c.SMTPPassword)
				require.Equal(t, "no-reply@example.com", c.SMTPFrom)
			},
		},
		{
			name:     "in development the SMTP host and sender may be empty (emails are logged)",
			override: map[string]string{"ENVIRONMENT": "development", "SMTP_HOST": "", "SMTP_FROM": ""},
			wantCheck: func(t *testing.T, c Config) {
				require.Empty(t, c.SMTPHost)
			},
		},
		{name: "outside development the SMTP host is required", override: map[string]string{"SMTP_HOST": ""}, wantErr: "SMTP_HOST is required"},
		{name: "outside development the sender is required", override: map[string]string{"SMTP_FROM": ""}, wantErr: "SMTP_FROM is required"},
		{name: "in development with an SMTP host (a local mail sink) the sender is required: every send would fail without it",
			override: map[string]string{"ENVIRONMENT": "development", "SMTP_HOST": "localhost", "SMTP_FROM": ""},
			wantErr:  "SMTP_FROM is required"},
		{name: "a sender that isn't an address", override: map[string]string{"SMTP_FROM": "nobody"}, wantErr: `SMTP_FROM "nobody" is not an email address`},
		{name: "an SMTP port that isn't a number", override: map[string]string{"SMTP_PORT": "smtp"}, wantErr: "SMTP_PORT"},
		{name: "an SMTP port out of range", override: map[string]string{"SMTP_PORT": "70000"}, wantErr: "SMTP_PORT 70000 is not a port"},
		{name: "the app base URL is required", override: map[string]string{"APP_BASE_URL": ""}, wantErr: "APP_BASE_URL is required"},
		{name: "an app base URL with a trailing slash", override: map[string]string{"APP_BASE_URL": "https://app.example.com/"},
			wantErr: `APP_BASE_URL "https://app.example.com/" is not an http(s) URL`},
		{name: "an app base URL that isn't http(s)", override: map[string]string{"APP_BASE_URL": "ftp://app.example.com"},
			wantErr: "APP_BASE_URL"},
		{name: "an app base URL with a query", override: map[string]string{"APP_BASE_URL": "https://app.example.com?x=1"},
			wantErr: "APP_BASE_URL"},
		{name: "an app base URL that doesn't parse", override: map[string]string{"APP_BASE_URL": "https://exa mple.com"},
			wantErr: "APP_BASE_URL"},
		{
			name:     "an app base URL with a path",
			override: map[string]string{"APP_BASE_URL": "https://example.com/app"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "https://example.com/app", c.AppBaseURL)
			},
		},
		{name: "outside development ALLOWED_ORIGINS is required: empty refuses to start and the error says how to fix it (decision 0021)",
			override: map[string]string{"ALLOWED_ORIGINS": ""},
			wantErr: "config: ALLOWED_ORIGINS is required outside development: the front end's origins " +
				"(https://app.example.com), or none for a service without browser callers"},
		{name: "staging counts as outside development", override: map[string]string{"ENVIRONMENT": "staging", "ALLOWED_ORIGINS": " , "},
			wantErr: "ALLOWED_ORIGINS is required outside development"},
		{
			name:     "in development ALLOWED_ORIGINS may stay empty (CORS and the origin guard off, a warning at start)",
			override: map[string]string{"ENVIRONMENT": "development", "ALLOWED_ORIGINS": ""},
			wantCheck: func(t *testing.T, c Config) {
				require.Empty(t, c.AllowedOrigins)
			},
		},
		{
			name:     "none (any case) is a service without browser callers, stored as none",
			override: map[string]string{"ALLOWED_ORIGINS": " None "},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{"none"}, c.AllowedOrigins)
			},
		},
		{name: "none can't be combined with origins", override: map[string]string{"ALLOWED_ORIGINS": "none,https://app.example.com"},
			wantErr: "ALLOWED_ORIGINS none can't be combined with origins"},
		{name: "none can't be combined with origins wherever it stands (last, upper case)",
			override: map[string]string{"ALLOWED_ORIGINS": "https://app.example.com,NONE"},
			wantErr:  "ALLOWED_ORIGINS none can't be combined with origins"},
		{name: "none combined with origins is said once, however many nones are listed",
			override:     map[string]string{"ALLOWED_ORIGINS": "none,https://app.example.com,none"},
			wantExactErr: "config: ALLOWED_ORIGINS none can't be combined with origins"},
		{name: "none listed twice with no origin refuses to start and says so, not that origins were given",
			override:     map[string]string{"ALLOWED_ORIGINS": "none, NONE"},
			wantExactErr: "config: ALLOWED_ORIGINS none is listed more than once: write it once"},
		{
			name:     "allowed origins read as a list, normalised to lowercase without a trailing slash",
			override: map[string]string{"ALLOWED_ORIGINS": " https://App.Example.com/ ,http://localhost:5173"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{"https://app.example.com", "http://localhost:5173"}, c.AllowedOrigins)
			},
		},
		{name: "an allowed origin with a path is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://example.com/app"},
			wantErr: `config: ALLOWED_ORIGINS entry "https://example.com/app" is not an origin (scheme://host[:port])`},
		{name: "an allowed origin with a query is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://example.com?x=1"},
			wantErr: `ALLOWED_ORIGINS entry "https://example.com?x=1"`},
		{name: "an allowed origin with an empty query is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://example.com?"},
			wantErr: `ALLOWED_ORIGINS entry "https://example.com?"`},
		{name: "an allowed origin with a fragment is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://example.com#top"},
			wantErr: `ALLOWED_ORIGINS entry "https://example.com#top"`},
		{name: "an allowed origin with user info is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://user:pw@example.com"},
			wantErr: `ALLOWED_ORIGINS entry "https://user:pw@example.com"`},
		{name: "an allowed origin with an empty port is refused (no browser sends one)", override: map[string]string{"ALLOWED_ORIGINS": "https://app.example.com:"},
			wantErr: `ALLOWED_ORIGINS entry "https://app.example.com:"`},
		{name: "an allowed origin with a scheme outside the allowlist is refused", override: map[string]string{"ALLOWED_ORIGINS": "ftp://example.com"},
			wantErr: `ALLOWED_ORIGINS entry "ftp://example.com"`},
		{
			name:     "a hybrid app's own origin (Capacitor / Ionic WebView on iOS) is accepted, normalised",
			override: map[string]string{"ALLOWED_ORIGINS": "https://app.example.com,Capacitor://Localhost,ionic://localhost/"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{"https://app.example.com", "capacitor://localhost", "ionic://localhost"}, c.AllowedOrigins)
			},
		},
		{name: "previous JWT public keys are a trimmed comma-separated list, in order",
			override: map[string]string{"EC_PUBLIC_KEY_PATHS_PREVIOUS": " keys/2025.pem , ,keys/2024.pem"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{"keys/2025.pem", "keys/2024.pem"}, c.ECPublicKeyPathsPrevious)
			},
		},
		{name: "a browser-internal scheme is refused (file:// pages send Origin null)", override: map[string]string{"ALLOWED_ORIGINS": "file://localhost"},
			wantErr: `ALLOWED_ORIGINS entry "file://localhost"`},
		{name: "the literal null origin is refused (sandboxed frames, file:// pages)", override: map[string]string{"ALLOWED_ORIGINS": "null"},
			wantErr: `ALLOWED_ORIGINS entry "null"`},
		{name: "an app scheme still needs a host", override: map[string]string{"ALLOWED_ORIGINS": "capacitor://"},
			wantErr: `ALLOWED_ORIGINS entry "capacitor://"`},
		{name: "an allowed origin without a scheme is refused", override: map[string]string{"ALLOWED_ORIGINS": "example.com"},
			wantErr: `ALLOWED_ORIGINS entry "example.com"`},
		{name: "an allowed origin without a host is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://:8080"},
			wantErr: `ALLOWED_ORIGINS entry "https://:8080"`},
		{name: "a wildcard origin is refused", override: map[string]string{"ALLOWED_ORIGINS": "*"},
			wantErr: `ALLOWED_ORIGINS entry "*"`},
		{name: "an allowed origin that doesn't parse is refused", override: map[string]string{"ALLOWED_ORIGINS": "https://exa mple.com"},
			wantErr: `ALLOWED_ORIGINS entry "https://exa mple.com"`},
		{
			name:     "trusted proxies read as a trimmed list of IPs and CIDRs",
			override: map[string]string{"TRUSTED_PROXIES": " 10.0.0.1, 192.168.0.0/16 ,,2001:db8::1"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{"10.0.0.1", "192.168.0.0/16", "2001:db8::1"}, c.TrustedProxies)
			},
		},
		{name: "outside development TRUSTED_PROXIES is required: empty refuses to start and the error says how to fix it (decision 0021, amended 2026-12-31)",
			override: map[string]string{"TRUSTED_PROXIES": " , "},
			wantExactErr: "config: TRUSTED_PROXIES is required outside development: the reverse proxy's address the requests " +
				"arrive from (the client_ip of the access log behind it), or none when clients connect directly"},
		{name: "staging counts as outside development for TRUSTED_PROXIES", override: map[string]string{"ENVIRONMENT": "staging", "TRUSTED_PROXIES": ""},
			wantErr: "TRUSTED_PROXIES is required outside development"},
		{
			name:     "in development TRUSTED_PROXIES may stay empty: no proxy trusted",
			override: map[string]string{"ENVIRONMENT": "development", "TRUSTED_PROXIES": ""},
			wantCheck: func(t *testing.T, c Config) {
				require.Empty(t, c.TrustedProxies)
			},
		},
		{
			name:     "TRUSTED_PROXIES=none (any case, trimmed) is accepted outside development and stored as none",
			override: map[string]string{"TRUSTED_PROXIES": " None "},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{platformconstant.NoTrustedProxies}, c.TrustedProxies)
			},
		},
		{name: "TRUSTED_PROXIES none next to a proxy is refused", override: map[string]string{"TRUSTED_PROXIES": "none,10.0.0.1"},
			wantExactErr: "config: TRUSTED_PROXIES none can't be combined with proxies"},
		{name: "TRUSTED_PROXIES none twice is refused", override: map[string]string{"TRUSTED_PROXIES": "none,NONE"},
			wantExactErr: "config: TRUSTED_PROXIES none is listed more than once: write it once"},
		{name: "TRUSTED_PROXIES none after a proxy is refused too", override: map[string]string{"TRUSTED_PROXIES": "10.0.0.1,NONE"},
			wantExactErr: "config: TRUSTED_PROXIES none can't be combined with proxies"},
		{name: "TRUSTED_PROXIES none twice around a proxy gives one error, the mix", override: map[string]string{"TRUSTED_PROXIES": "none,10.0.0.1,none"},
			wantExactErr: "config: TRUSTED_PROXIES none can't be combined with proxies"},
		{
			name:     "TRUSTED_PROXIES=none is accepted in development too",
			override: map[string]string{"ENVIRONMENT": "development", "TRUSTED_PROXIES": "none"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, []string{platformconstant.NoTrustedProxies}, c.TrustedProxies)
			},
		},
		{name: "outside development COOKIE_SECURE=false is refused: the session cookies would go over plain HTTP (decision 0021, amended 2026-12-31)",
			override: map[string]string{"COOKIE_SECURE": "false"},
			wantExactErr: "config: COOKIE_SECURE=false is refused outside development: the session cookies would also " +
				"be sent over plain HTTP, where anyone on the network can read them"},
		{name: "staging counts as outside development for COOKIE_SECURE", override: map[string]string{"ENVIRONMENT": "staging", "COOKIE_SECURE": "0"},
			wantErr: "COOKIE_SECURE=false is refused outside development"},
		{
			name:     "outside development COOKIE_SECURE=true is accepted",
			override: map[string]string{"COOKIE_SECURE": "true"},
			wantCheck: func(t *testing.T, c Config) {
				require.True(t, c.CookieSecure)
			},
		},
		{name: "a trusted proxy that is neither an IP nor a CIDR", override: map[string]string{"TRUSTED_PROXIES": "10.0.0.1,proxy.local"},
			wantErr: `TRUSTED_PROXIES: "proxy.local" is not an IP or a CIDR`},
		{name: "a trusted proxy CIDR with a bad mask", override: map[string]string{"TRUSTED_PROXIES": "10.0.0.0/33"},
			wantErr: `TRUSTED_PROXIES: "10.0.0.0/33"`},
		{
			name:     "log format and level read",
			override: map[string]string{"LOG_FORMAT": "json", "LOG_LEVEL": "debug"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "json", c.LogFormat)
				require.Equal(t, "debug", c.LogLevel)
			},
		},
		{name: "an invalid log format", override: map[string]string{"LOG_FORMAT": "xml"}, wantErr: "LOG_FORMAT"},
		{name: "an invalid log level", override: map[string]string{"LOG_LEVEL": "loud"}, wantErr: `log level "loud"`},
		{
			name:     "no refresh duration: 7 days",
			override: map[string]string{"REFRESH_TOKEN_DURATION": ""},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, 7*24*time.Hour, c.RefreshTokenDuration)
			},
		},
		{
			name:     "a refresh duration read",
			override: map[string]string{"REFRESH_TOKEN_DURATION": "720h"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, 720*time.Hour, c.RefreshTokenDuration)
			},
		},
		{
			name:     "an untrusted session duration read",
			override: map[string]string{"UNTRUSTED_SESSION_DURATION": "24h"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, 24*time.Hour, c.UntrustedSessionDuration)
			},
		},
		{
			name:     "optional cookie knobs read (Secure off in development)",
			override: map[string]string{"ENVIRONMENT": "development", "COOKIE_SECURE": "false", "COOKIE_DOMAIN": "example.com"},
			wantCheck: func(t *testing.T, c Config) {
				require.False(t, c.CookieSecure)
				require.Equal(t, "example.com", c.CookieDomain)
			},
		},
		{name: "a server .env from before pgx (DB_DRIVER set, or empty) still loads: the key is ignored (decision 0048)",
			override:  map[string]string{"DB_DRIVER": "postgres"},
			wantCheck: func(t *testing.T, c Config) { require.Equal(t, validEnv["DB_SOURCE"], c.DBSource) }},
		{name: "DB_DRIVER empty is not a missing key any more", override: map[string]string{"DB_DRIVER": ""},
			wantCheck: func(t *testing.T, c Config) { require.Equal(t, validEnv["DB_SOURCE"], c.DBSource) }},
		{name: "tracing is off by default, with the 10% ratio ready", wantCheck: func(t *testing.T, c Config) {
			require.Empty(t, c.OTLPEndpoint)
			require.InDelta(t, 0.1, c.TraceSampleRatio, 0)
		}},
		{name: "an OTLP endpoint and a ratio are read (decision 0049)",
			override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": " http://observability_tempo:4318 ", "OTEL_TRACES_SAMPLER_ARG": "0.25"},
			wantCheck: func(t *testing.T, c Config) {
				require.Equal(t, "http://observability_tempo:4318", c.OTLPEndpoint)
				require.InDelta(t, 0.25, c.TraceSampleRatio, 0)
			}},
		{name: "an https endpoint with a trailing slash is fine", override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://otel.example.com/"},
			wantCheck: func(t *testing.T, c Config) { require.Equal(t, "https://otel.example.com/", c.OTLPEndpoint) }},
		{name: "a ratio of 0 keeps no new trace, and is allowed", override: map[string]string{"OTEL_TRACES_SAMPLER_ARG": "0"},
			wantCheck: func(t *testing.T, c Config) { require.InDelta(t, 0.0, c.TraceSampleRatio, 0) }},
		{name: "an endpoint with a user and password is refused, the value not echoed",
			override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://svc:hunter2@otel.example.com"},
			wantErr:  "OTEL_EXPORTER_OTLP_ENDPOINT must be http(s)://host[:port]", wantNot: "hunter2"},
		{name: "an endpoint with a path is refused (the exporter adds /v1/traces)",
			override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://tempo:4318/v1/traces"}, wantErr: "OTEL_EXPORTER_OTLP_ENDPOINT must be"},
		{name: "an endpoint with a query is refused, the value not echoed",
			override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://tempo:4318?token=abc123secret"},
			wantErr:  "OTEL_EXPORTER_OTLP_ENDPOINT must be", wantNot: "abc123secret"},
		{name: "an endpoint that isn't http(s) is refused", override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "grpc://tempo:4317"},
			wantErr: "OTEL_EXPORTER_OTLP_ENDPOINT must be"},
		{name: "an endpoint with no host is refused", override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://:4318"},
			wantErr: "OTEL_EXPORTER_OTLP_ENDPOINT must be"},
		{name: "an endpoint with a port out of range is refused", override: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://tempo:70000"},
			wantErr: "OTEL_EXPORTER_OTLP_ENDPOINT has an invalid port"},
		{name: "a ratio above 1 is refused", override: map[string]string{"OTEL_TRACES_SAMPLER_ARG": "1.5"},
			wantErr: "OTEL_TRACES_SAMPLER_ARG 1.5 must be between 0 and 1"},
		{name: "a negative ratio is refused", override: map[string]string{"OTEL_TRACES_SAMPLER_ARG": "-0.1"},
			wantErr: "OTEL_TRACES_SAMPLER_ARG -0.1 must be between 0 and 1"},
		{name: "a ratio that isn't a number is refused", override: map[string]string{"OTEL_TRACES_SAMPLER_ARG": "ten percent"},
			wantErr: "OTEL_TRACES_SAMPLER_ARG"},
		{name: "a NaN ratio is refused", override: map[string]string{"OTEL_TRACES_SAMPLER_ARG": "NaN"},
			wantErr: "must be between 0 and 1"},
		{name: "a missing required var", override: map[string]string{"CLIENT_ID": ""}, wantErr: "CLIENT_ID is required"},
		{name: "an invalid duration", override: map[string]string{"ACCESS_TOKEN_DURATION": "soon"}, wantErr: "ACCESS_TOKEN_DURATION"},
		{name: "an invalid refresh duration", override: map[string]string{"REFRESH_TOKEN_DURATION": "later"}, wantErr: "REFRESH_TOKEN_DURATION"},
		{name: "an invalid untrusted session duration", override: map[string]string{"UNTRUSTED_SESSION_DURATION": "never"}, wantErr: "UNTRUSTED_SESSION_DURATION"},
		{name: "a negative access token lifetime is refused (every token would be born expired)", override: map[string]string{"ACCESS_TOKEN_DURATION": "-15m"},
			wantErr: "config: ACCESS_TOKEN_DURATION -15m0s is negative"},
		{name: "a negative refresh token lifetime is refused, not replaced by the default", override: map[string]string{"REFRESH_TOKEN_DURATION": "-1h"},
			wantErr: "config: REFRESH_TOKEN_DURATION -1h0m0s is negative"},
		{name: "a negative untrusted session cap is refused, not replaced by the default", override: map[string]string{"UNTRUSTED_SESSION_DURATION": "-24h"},
			wantErr: "config: UNTRUSTED_SESSION_DURATION -24h0m0s is negative"},
		{name: "an invalid bool", override: map[string]string{"COOKIE_SECURE": "maybe"}, wantErr: "COOKIE_SECURE"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range validEnv {
				t.Setenv(k, v)
			}
			t.Setenv("UNTRUSTED_SESSION_DURATION", "")
			t.Setenv("COOKIE_DOMAIN", "")
			t.Setenv("LOG_FORMAT", "")
			t.Setenv("LOG_LEVEL", "")
			t.Setenv("SMTP_PORT", "")
			t.Setenv("ACTIVITY_LOG_RETENTION", "")
			t.Setenv("MAX_REQUEST_BODY_BYTES", "")
			t.Setenv("SECURITY_ALERT_UNAUTHORIZED_PER_IP", "")
			t.Setenv("SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER", "")
			t.Setenv("SECURITY_ALERT_NOT_FOUND_PER_USER", "")
			t.Setenv("SECURITY_ALERT_ADMIN_WRITES_PER_USER", "")
			t.Setenv("TELEGRAM_BOT_TOKEN", "")
			t.Setenv("TELEGRAM_CHAT_ID", "")
			t.Setenv("REDIS_URL", "")
			t.Setenv("METRICS_ADDRESS", "")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
			t.Setenv("OTEL_TRACES_SAMPLER_ARG", "")
			t.Setenv("API_KEYS", "")
			t.Setenv("LOGIN_OTP_TEST_ACCOUNTS", "")
			t.Setenv("SMTP_USERNAME", "")
			t.Setenv("SMTP_PASSWORD", "")
			for k, v := range tc.override {
				t.Setenv(k, v)
			}

			c, err := LoadConfig(t.TempDir())
			if tc.wantExactErr != "" {
				require.EqualError(t, err, tc.wantExactErr)
				return
			}
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				if tc.wantNot != "" {
					require.NotContains(t, err.Error(), tc.wantNot)
				}
				return
			}
			require.NoError(t, err)
			tc.wantCheck(t, c)
		})
	}
}

func TestLoadConfig_EnvFile_U(t *testing.T) {
	testCases := []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "a .env file is read", content: "ENVIRONMENT=from-file\n"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range validEnv {
				if k != "ENVIRONMENT" {
					t.Setenv(k, v)
				}
			}
			t.Setenv("ENVIRONMENT", "")
			_ = os.Unsetenv("ENVIRONMENT")

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte(tc.content), 0o600))

			c, err := LoadConfig(dir)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "from-file", c.Environment)
		})
	}
}
