package netguard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestNewClient_RefusesNonPublicServer_U uses the real client against a local server: the policy allows the
// server's host and port, so only the address check stands between the request and the server.
func TestNewClient_RefusesNonPublicServer_U(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]

	testCases := []struct {
		name       string
		url        string
		host       string
		hiddenAddr string // resolved, never in the error
	}{
		{name: "a loopback IP literal is refused at the connection", url: "http://127.0.0.1:" + port + "/", host: "127.0.0.1:" + port},
		{name: "a host name resolving to loopback is refused without naming the address", url: "http://localhost:" + port + "/", host: "localhost:" + port, hiddenAddr: "127.0.0.1"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(Policy{Schemes: []string{"http"}, Hosts: []string{tc.host}}, 2*time.Second)
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tc.url, nil)
			require.NoError(t, err)

			resp, err := client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}

			require.ErrorIs(t, err, ErrBlocked)
			require.NotContains(t, err.Error(), "dial tcp", "the dialer's error (with the resolved address) is replaced")
			if tc.hiddenAddr != "" {
				require.NotContains(t, err.Error(), tc.hiddenAddr, "the resolved address never reaches the error")
			}
			require.Zero(t, hits.Load(), "the server was never reached")
		})
	}
}

// TestNewTransport_U shows the transport itself: it connects when the address check allows the address, it
// takes no proxy from the environment, and the production check refuses the same server.
func TestNewTransport_U(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	testCases := []struct {
		name     string
		allowed  func(netip.Addr) bool
		wantBody string
		wantErr  error
	}{
		{name: "an allowed address is fetched", allowed: func(netip.Addr) bool { return true }, wantBody: "ok"},
		{name: "a refused address is never fetched", allowed: Allowed, wantErr: ErrBlocked},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTransport(tc.allowed, 2*time.Second)
			defer tr.CloseIdleConnections()
			require.Nil(t, tr.Proxy, "no proxy from the environment: a proxy would dial the target past the check")

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
			require.NoError(t, err)
			resp, err := tr.RoundTrip(req)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, tc.wantBody, string(body))
		})
	}
}

// fakeTransport answers from a map of URL → Location (a redirect) and records every request it was sent.
type fakeTransport struct {
	redirects map[string]string
	sent      []string
}

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.sent = append(f.sent, req.URL.String())
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: req}
	if loc, ok := f.redirects[req.URL.String()]; ok {
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", loc)
	}
	return resp, nil
}

// closeTracker is a request body that records whether it was closed.
type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

// TestNewClient_ChecksEveryRequest_U: the policy is checked on the first request and on every redirect, before
// it is sent; the redirect count is capped.
func TestNewClient_ChecksEveryRequest_U(t *testing.T) {
	policy := Policy{Schemes: []string{"https"}, Hosts: []string{"a.example.com", "b.example.com"}}
	chain := func(n int) map[string]string { // a.example.com/0 → /1 → … → /n
		m := map[string]string{}
		for i := range n {
			m["https://a.example.com/"+strconv.Itoa(i)] = "https://a.example.com/" + strconv.Itoa(i+1)
		}
		return m
	}

	testCases := []struct {
		name      string
		url       string
		method    string
		redirects map[string]string
		wantErr   error
		wantSent  []string
	}{
		{
			name:     "an allowed URL is sent",
			url:      "https://a.example.com/x",
			wantSent: []string{"https://a.example.com/x"},
		},
		{
			name:     "a URL the policy refuses is never sent and its body is closed",
			url:      "https://evil.example.net/x",
			method:   http.MethodPost,
			wantErr:  ErrBlocked,
			wantSent: nil,
		},
		{
			name:      "a redirect to another allowed host is followed",
			url:       "https://a.example.com/x",
			redirects: map[string]string{"https://a.example.com/x": "https://b.example.com/y"},
			wantSent:  []string{"https://a.example.com/x", "https://b.example.com/y"},
		},
		{
			name:      "a redirect to the metadata address is refused before it is sent",
			url:       "https://a.example.com/x",
			redirects: map[string]string{"https://a.example.com/x": "http://169.254.169.254/latest/meta-data/"},
			wantErr:   ErrBlocked,
			wantSent:  []string{"https://a.example.com/x"},
		},
		{
			name:      "a redirect to a host not listed is refused before it is sent",
			url:       "https://a.example.com/x",
			redirects: map[string]string{"https://a.example.com/x": "https://evil.example.net/"},
			wantErr:   ErrBlocked,
			wantSent:  []string{"https://a.example.com/x"},
		},
		{
			name:      "a redirect to file:// is refused",
			url:       "https://a.example.com/x",
			redirects: map[string]string{"https://a.example.com/x": "file:///etc/passwd"},
			wantErr:   ErrBlocked,
			wantSent:  []string{"https://a.example.com/x"},
		},
		{
			name:      "MaxRedirects redirects are followed",
			url:       "https://a.example.com/0",
			redirects: chain(MaxRedirects),
			wantSent:  sentChain(MaxRedirects),
		},
		{
			name:      "one redirect more than MaxRedirects stops the client",
			url:       "https://a.example.com/0",
			redirects: chain(MaxRedirects + 1),
			wantSent:  sentChain(MaxRedirects),
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeTransport{redirects: tc.redirects}
			client := newClient(policy, time.Second, fake)
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			body := &closeTracker{Reader: strings.NewReader("payload")}
			req, err := http.NewRequestWithContext(context.Background(), method, tc.url, body)
			require.NoError(t, err)

			resp, err := client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}

			require.Equal(t, tc.wantSent, fake.sent)
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case len(tc.redirects) > MaxRedirects:
				require.ErrorContains(t, err, "more than 5 redirects")
			default:
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, resp.StatusCode)
			}
			if len(tc.wantSent) == 0 {
				require.True(t, body.closed, "a refused request's body is closed")
			}
		})
	}
}

func TestNewClient_Settings_U(t *testing.T) {
	testCases := []struct {
		name    string
		timeout time.Duration
	}{
		{name: "the timeout covers the whole exchange", timeout: 3 * time.Second},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(Policy{}, tc.timeout)
			require.Equal(t, tc.timeout, client.Timeout)
			gt, ok := client.Transport.(guardedTransport)
			require.True(t, ok, "every request goes through the policy check")
			tr, ok := gt.base.(*http.Transport)
			require.True(t, ok)
			require.Nil(t, tr.Proxy)
			require.Equal(t, tc.timeout, tr.TLSHandshakeTimeout)
			require.Equal(t, tc.timeout, tr.ResponseHeaderTimeout)
		})
	}
}

func sentChain(n int) []string {
	out := make([]string, 0, n+1)
	for i := 0; i <= n; i++ {
		out = append(out, "https://a.example.com/"+strconv.Itoa(i))
	}
	return out
}
