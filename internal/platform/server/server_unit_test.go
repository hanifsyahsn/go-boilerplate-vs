package server

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang/mock/gomock"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	middlewaresqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestNewServer_U(t *testing.T) {
	testCases := []struct {
		name    string
		sec     Security
		wantErr string
	}{
		{name: "a valid security setup: the server listens on SERVER_ADDRESS",
			sec: Security{TrustedProxies: []string{"10.0.0.1"}, AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})}},
		{name: "a security setup the router refuses: no server, the error passed on (main stops)",
			sec: Security{}, wantErr: "AuthIPLimit is required"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			srv, err := NewServer(config.Config{ServerAddress: ":9999"}, "v", jwttoken.NewMockM(ctrl),
				middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(), tc.sec)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, srv)
				return
			}
			require.NoError(t, err)
			require.Equal(t, ":9999", srv.httpServer.Addr)
			require.NotNil(t, srv.httpServer.Handler)
			// decision 0031: no slow or idle client holds a connection for ever
			require.Equal(t, 10*time.Second, srv.httpServer.ReadHeaderTimeout, "headers within 10 s")
			require.Equal(t, 30*time.Second, srv.httpServer.ReadTimeout, "the whole request within 30 s")
			require.Equal(t, 30*time.Second, srv.httpServer.WriteTimeout, "the answer within 30 s")
			require.Equal(t, 120*time.Second, srv.httpServer.IdleTimeout, "an idle keep-alive closed after 120 s, after nginx's 60 s")
			require.Equal(t, 64<<10, srv.httpServer.MaxHeaderBytes, "headers capped at 64 KiB, not Go's 1 MiB")
		})
	}
}

func TestGinMode_U(t *testing.T) {
	testCases := []struct {
		name        string
		environment string
		want        string
	}{
		{name: "development keeps gin's debug mode", environment: "development", want: gin.DebugMode},
		{name: "production runs in release mode", environment: "production", want: gin.ReleaseMode},
		{name: "any other environment (staging) runs in release mode", environment: "staging", want: gin.ReleaseMode},
		{name: "a different spelling isn't development: release, the safe side", environment: "Development", want: gin.ReleaseMode},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, GinMode(tc.environment))
		})
	}
}

// TestNewServer_HeaderLimit_U serves the real http.Server on a local port:
// headers over the 64 KiB cap (decision 0031) are refused with a 431 before
// the router runs; a request with big but normal cookies passes.
func TestNewServer_HeaderLimit_U(t *testing.T) {
	testCases := []struct {
		name       string
		cookieSize int
		wantCode   int
	}{
		{name: "32 KiB of cookies (more than any real client sends) reach the router", cookieSize: 32 << 10, wantCode: http.StatusOK},
		{name: "100 KiB of headers are a 431, the router never runs", cookieSize: 100 << 10, wantCode: http.StatusRequestHeaderFieldsTooLarge},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			limit := ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})
			srv, err := NewServer(config.Config{ServerAddress: "127.0.0.1:0"}, "v", jwttoken.NewMockM(ctrl),
				middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(), Security{AuthIPLimit: limit, PublicIPLimit: limit})
			require.NoError(t, err)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			go func() { _ = srv.httpServer.Serve(ln) }()
			defer func() { _ = srv.httpServer.Close() }()

			req, err := http.NewRequest(http.MethodGet, "http://"+ln.Addr().String()+"/healthz", nil)
			require.NoError(t, err)
			req.Header.Set("Cookie", "x="+strings.Repeat("a", tc.cookieSize))
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()

			require.Equal(t, tc.wantCode, resp.StatusCode)
		})
	}
}
