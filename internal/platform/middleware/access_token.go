package middleware

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestuser"
)

// AccessStatusReader is the one lookup the middleware needs from the DB —
// satisfied by the middleware's own sqlc Queries (see query/queries.sql).
type AccessStatusReader interface {
	GetAccessStatus(ctx context.Context, arg sqlc.GetAccessStatusParams) (sqlc.GetAccessStatusRow, error)
}

// AccountInactiveMessage is the 401 detail for a valid token whose user has
// been deactivated (or deleted) since it was issued. Refresh and login say the
// same, with CodeAccountInactive.
const AccountInactiveMessage = "Your account is no longer active."

// SessionEndedMessage is the 401 detail for a valid token whose session was
// revoked since it was issued (logout, a remote sign-out, a password change).
const SessionEndedMessage = "Your session has ended. Please sign in again."

// The 401 codes that tell a client not to refresh but to sign in again
// (decision 0020): it branches on the code, never on the detail text. A plain
// CodeUnauthorized from this middleware (no / bad / expired token) means
// "refresh once, then retry". Declared here, not in apperror (decision 0015),
// because refresh and login return them too and this package can't import a
// feature.
var (
	// CodeSessionEnded: the token's session was signed out.
	CodeSessionEnded = apperror.NewCode("session_ended", http.StatusUnauthorized)
	// CodeAccountInactive: the account is deactivated or gone.
	CodeAccountInactive = apperror.NewCode("account_inactive", http.StatusUnauthorized)
)

// AccessTokenMiddleware authenticates a request from its access token (cookie
// first, then `Authorization: Bearer`) and then checks, in one query, that the
// token's user is still active and its session (the `sid` claim) still live —
// a valid signature and an unexpired token aren't enough on their own, or a
// deactivated user or a signed-out device could keep using the API until the
// token ran out. A token without a valid sid (issued before sessions) is a
// 401 like an invalid one. It sets the caller's user id, role (read from the
// database in the same query, never from the token) and session id in the
// context.
func AccessTokenMiddleware(jwt jwttoken.M, status AccessStatusReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		tokenString, err := extractToken(c)
		if err != nil {
			unauthorized(c, apperror.CodeUnauthorized, apperror.CodeUnauthorized.SafeToThrow(), err)
			return
		}

		claims, err := jwt.VerifyAccessToken(tokenString)
		if err != nil {
			unauthorized(c, apperror.CodeUnauthorized, apperror.CodeUnauthorized.SafeToThrow(),
				fmt.Errorf("jwt.VerifyAccessToken() (Access Token Middleware): %w", err))
			return
		}

		userID, err := jwttoken.SubjectID(claims)
		if err != nil {
			// defensive: VerifyAccessToken already checked sub
			unauthorized(c, apperror.CodeUnauthorized, apperror.CodeUnauthorized.SafeToThrow(),
				fmt.Errorf("jwttoken.SubjectID() (Access Token Middleware): %w", err))
			return
		}

		sessionID, err := jwttoken.SessionID(claims)
		if err != nil {
			unauthorized(c, apperror.CodeUnauthorized, apperror.CodeUnauthorized.SafeToThrow(),
				fmt.Errorf("jwttoken.SessionID() (Access Token Middleware): %w", err))
			return
		}

		st, err := status.GetAccessStatus(c.Request.Context(), sqlc.GetAccessStatusParams{SessionID: sessionID, UserID: userID})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			unauthorized(c, CodeAccountInactive, AccountInactiveMessage,
				fmt.Errorf("GetAccessStatus() (Access Token Middleware): user %d not found: %w", userID, err))
			return
		case err != nil:
			jsonapi.WriteErrorsContext(handlerutil.RequestContext(c), c.Writer, apperror.New(apperror.CodeInternal,
				apperror.CodeInternal.SafeToThrow(), fmt.Errorf("GetAccessStatus() (Access Token Middleware): %w", err)))
			c.Abort()
			return
		case !st.IsActive:
			unauthorized(c, CodeAccountInactive, AccountInactiveMessage,
				fmt.Errorf("GetAccessStatus() (Access Token Middleware): user %d is not active", userID))
			return
		case !st.SessionLive:
			unauthorized(c, CodeSessionEnded, SessionEndedMessage,
				fmt.Errorf("GetAccessStatus() (Access Token Middleware): session %s of user %d is not live", sessionID, userID))
			return
		}

		c.Set(internalsharedconstant.UserIDKey, userID)
		c.Set(internalsharedconstant.SessionIDKey, sessionID)
		// The request context too: the access log, the error writer and other
		// middlewares log with c.Request.Context(), which doesn't see gin keys.
		c.Request = c.Request.WithContext(requestuser.With(c.Request.Context(), userID))

		// The role is the one stored now, not the token's: a demoted admin loses
		// the admin routes at once, a promoted user gains them at once. The
		// token's role claim stays for clients that show it; it grants nothing.
		c.Set(internalsharedconstant.UserRoleKey, st.Role)

		c.Next()
	}
}

// extractToken reads the access token from its cookie, falling back to an
// `Authorization: Bearer <token>` header.
func extractToken(c *gin.Context) (string, error) {
	if token, err := c.Cookie(internalsharedconstant.AccessTokenCookieKey); err == nil && token != "" {
		return token, nil
	}

	authHeader := c.GetHeader(platformconstant.AuthorizationHeaderKey)
	if strings.TrimSpace(authHeader) == "" {
		return "", errors.New("extractToken() (Access Token Middleware): no access token in the cookie or the authorization header")
	}

	fields := strings.Fields(authHeader)
	if len(fields) != 2 || fields[0] != platformconstant.AuthorizationBearerKey {
		return "", errors.New("extractToken() (Access Token Middleware): invalid authorization header format")
	}

	return fields[1], nil
}

func unauthorized(c *gin.Context, code apperror.Code, message string, err error) {
	jsonapi.WriteErrorsContext(handlerutil.RequestContext(c), c.Writer, apperror.New(code, message, err))
	c.Abort()
}
