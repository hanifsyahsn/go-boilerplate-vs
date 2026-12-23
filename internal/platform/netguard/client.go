package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// MaxRedirects is how many redirects a client from NewClient follows before it gives up.
const MaxRedirects = 5

// NewClient returns an *http.Client for fetching URLs from users under p: every request — the first and each
// redirect — must pass p.Check, every connection only reaches an Allowed address (Control), the environment's
// HTTP(S)_PROXY is ignored (a proxy would dial the target for us, past the address check), at most
// MaxRedirects redirects are followed, and the whole exchange ends after timeout. Read the body through an
// io.LimitReader: the client doesn't cap its size.
func NewClient(p Policy, timeout time.Duration) *http.Client {
	return newClient(p, timeout, newTransport(Allowed, timeout))
}

func newClient(p Policy, timeout time.Duration, base http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: guardedTransport{policy: p, base: base},
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return fmt.Errorf("netguard: more than %d redirects", MaxRedirects)
			}
			return nil
		},
	}
}

func newTransport(allowed func(netip.Addr) bool, timeout time.Duration) *http.Transport {
	dialer := &net.Dialer{Timeout: timeout, Control: control(allowed)}
	return &http.Transport{
		Proxy:                  nil, // never from the environment: see NewClient
		DialContext:            dialContext(dialer),
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           10,
		IdleConnTimeout:        90 * time.Second,
	}
}

// dialContext dials through d and replaces a refusal by Control with a plain ErrBlocked: the dialer's
// *net.OpError carries the resolved address, which must not reach an error message or a log (decision 0028).
func dialContext(d *net.Dialer) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := d.DialContext(ctx, network, address)
		if errors.Is(err, ErrBlocked) {
			return nil, fmt.Errorf("%w: address not public", ErrBlocked)
		}
		return conn, err
	}
}

// guardedTransport checks each request's URL against the policy before it is sent; http.Client sends every
// redirect through its Transport, so redirects are checked too.
type guardedTransport struct {
	policy Policy
	base   http.RoundTripper
}

func (t guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.policy.Check(req.URL); err != nil {
		if req.Body != nil {
			_ = req.Body.Close() // a RoundTripper must close the body, even on error
		}
		return nil, err
	}
	return t.base.RoundTrip(req)
}
