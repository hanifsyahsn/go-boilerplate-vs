package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"syscall"

	"github.com/gin-gonic/gin"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// Recovery turns a handler's panic into a JSON:API 500 and one log record, "panic recovered" with the value and the
// stack (the request id comes from ctx), and hands it to the panic hook (main's ops alert). It replaces gin's
// recovery, which prints the request's headers to stderr in debug mode and on a broken connection in any mode:
// Cookie (the session's access and refresh tokens) and every other header but Authorization. Nothing of the
// request is logged here (decision 0008: no body, query or header in a log).
//
// A connection the client already closed (EPIPE, ECONNRESET) is no bug: it is logged at warn without a stack,
// nothing is written and no alert is sent. A panic after the response started writes nothing more.
//
// http.ErrAbortHandler is net/http's own signal (a handler aborting its response on purpose, so the client sees it
// cut off): it is panicked on again, unchanged, for the server to close the connection — never answered as a 200.
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(http.ErrAbortHandler) // net/http's contract: the server aborts the response
			}
			ctx := handlerutil.RequestContext(c)
			if clientGone(recovered) {
				slog.WarnContext(ctx, "request: client connection closed", "err", recovered)
				c.Abort()
				return
			}
			slog.ErrorContext(ctx, "panic recovered", "panic", recovered, "stack", string(debug.Stack()))
			if !c.Writer.Written() {
				// No cause on the error: it was logged above with its stack, once. Written before the hook, so a
				// hook that panics itself can't cost the client its answer. On a ctx that can't be cancelled: a
				// panic is the server's bug, a 500 even when its client hung up (never 499, decision 0046), so the
				// 5xx alert and the activity log see it.
				jsonapi.WriteErrorsContext(context.WithoutCancel(ctx), c.Writer,
					apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(), nil))
			}
			c.Abort()
			utility.ReportPanic(ctx, recovered)
		}()
		c.Next()
	}
}

// clientGone says whether a panic only means the client hung up (gin's own test for a broken connection).
func clientGone(recovered any) bool {
	err, ok := recovered.(error)
	return ok && (errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET))
}
