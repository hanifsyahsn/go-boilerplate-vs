package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// Activity is one /api request, as the activity log keeps it (decision
// 0008). No body or query string: they can hold passwords and tokens.
type Activity struct {
	OccurredAt    time.Time // request start
	RequestID     string
	UserID        int64     // 0 = not signed in
	SessionID     uuid.UUID // uuid.Nil = not signed in
	Method        string
	Route         string // c.FullPath(), "" when none matched
	Path          string // c.Request.URL.Path (no query string)
	Status        int
	Latency       time.Duration
	ResponseBytes int
	ClientIP      string
	UserAgent     string
	APIClient     string // APIKey's client name, "" = not a machine call (never the key)
	LoginKey      string // LoginKey of a login attempt's email, "" = none (never the email)
}

// ActivityNoteKey is the gin key under which ActivityLog leaves an
// *ActivityNote for the handler and the service to fill (a value only the
// request's own code knows, such as the login identifier). A service reads it
// off its ctx (a *gin.Context, or a ctx derived from one).
const ActivityNoteKey = "activity_note"

// ActivityNote holds what the request's code adds to its activity row. One
// request is handled by one goroutine, so it needs no lock.
type ActivityNote struct {
	loginKey string
}

// LoginKey returns the login key noted on n, "" when none.
func (n *ActivityNote) LoginKey() string { return n.loginKey }

// loginKeyHexLen is how many hex characters of the SHA-256 the login key keeps
// (the api_activity_logs.login_key column size): 64 bits, enough to tell the
// accounts of one service apart.
const loginKeyHexLen = 16

// LoginKey is a login identifier as the activity log keeps it (decision 0029):
// the first 16 hex characters of the SHA-256 of the email folded the way the
// account lookup folds it, so every spelling of one account shares one key
// and the email itself is never stored.
func LoginKey(folded string) string {
	sum := sha256.Sum256([]byte(folded))
	return hex.EncodeToString(sum[:])[:loginKeyHexLen]
}

// NoteLoginIdentifier records on the request's activity row which account a
// login attempt was for (LoginKey of the folded email). Without ActivityLog
// in front (a unit test, a background job) it does nothing.
func NoteLoginIdentifier(ctx context.Context, folded string) {
	if n, ok := ctx.Value(ActivityNoteKey).(*ActivityNote); ok {
		n.loginKey = LoginKey(folded)
	}
}

// ActivityRecorder takes an Activity off the request path. Record must never
// block (a full queue drops).
type ActivityRecorder interface{ Record(Activity) }

// The api_activity_logs column sizes, in characters.
const (
	requestIDMaxRunes = 128
	methodMaxRunes    = 10
	routeMaxRunes     = 255
	pathMaxRunes      = 2048
	clientIPMaxRunes  = 64
	userAgentMaxRunes = 512
	apiClientMaxRunes = 100 // config.MaxAPIClientNameLength refuses longer names
)

// The probes: polled every few seconds (compose's healthcheck, a load balancer), so they get no activity row, no count
// in the request metrics and, when they pass, no access log line (decisions 0022 item 10, 0042).
const (
	healthzPath = "/healthz"
	readyzPath  = "/readyz"
)

// isProbe reports whether path is one of the probes.
func isProbe(path string) bool { return path == healthzPath || path == readyzPath }

// ActivityLog hands every request (404 / 405 / panics included: it runs right
// after AccessLog, outside recovery) to rec once it is answered. The caller
// comes from the gin keys AccessTokenMiddleware sets, a machine caller from
// the one APIKey sets. Values longer than
// their column are cut to that many runes; latency and size clamp to int32.
// The probes (/healthz, /readyz) aren't recorded. The request's code adds to its row through the
// ActivityNote left under ActivityNoteKey (NoteLoginIdentifier).
func ActivityLog(rec ActivityRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		if isProbe(path) {
			c.Next()
			return
		}

		note := &ActivityNote{}
		c.Set(ActivityNoteKey, note)
		c.Next()

		userID := c.GetInt64(internalsharedconstant.UserIDKey)
		sessionID, _ := c.Value(internalsharedconstant.SessionIDKey).(uuid.UUID)
		rec.Record(Activity{
			OccurredAt:    start,
			RequestID:     utility.TruncateRunes(c.Writer.Header().Get(requestid.Header), requestIDMaxRunes),
			UserID:        userID,
			SessionID:     sessionID,
			Method:        utility.TruncateRunes(c.Request.Method, methodMaxRunes),
			Route:         utility.TruncateRunes(c.FullPath(), routeMaxRunes),
			Path:          utility.TruncateRunes(path, pathMaxRunes),
			Status:        c.Writer.Status(),
			Latency:       time.Since(start),
			ResponseBytes: min(max(c.Writer.Size(), 0), math.MaxInt32),
			ClientIP:      utility.TruncateRunes(c.ClientIP(), clientIPMaxRunes),
			UserAgent:     utility.TruncateRunes(c.Request.UserAgent(), userAgentMaxRunes),
			APIClient:     utility.TruncateRunes(c.GetString(APIClientKey), apiClientMaxRunes),
			LoginKey:      note.loginKey,
		})
	}
}
