package upstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// maxRedirects bounds redirect hops on the Direct transport (same limit
// net/http uses for its default client).
const maxRedirects = 10

// Direct implements Upstream over a plain net/http client. It exists for
// out-of-host smoke tests and as a last-resort fallback
// (PROVIDER_HUB_TRANSPORT=direct); production traffic goes through
// HostHTTP so host transport policy applies.
type Direct struct {
	Client *http.Client
}

// NewDirect wraps client (a zero-value http.Client when nil) and installs
// a redirect guard UNLESS the caller already set CheckRedirect — a
// caller-provided policy always wins.
//
// Why the guard matters: redirect targets are attacker-controlled input
// on the same trust surface as the configured base URL, but they are only
// known at request time. Each hop is re-validated with the SSRF policy —
// https + public target by default, or unrestricted http/private when the
// request context carries WithAllowPrivate(true) (instances configured
// with allow-private-upstream, e.g. the POC mocks on loopback). A private
// or non-http(s) redirect is refused; DNS answers at redirect time are
// checked the same way as at configure time (best-effort, see
// config.ValidateUpstreamURL).
func NewDirect(client *http.Client) *Direct {
	if client == nil {
		client = &http.Client{}
	}
	d := &Direct{Client: client}
	if client.CheckRedirect == nil {
		client.CheckRedirect = d.checkRedirect
	}
	return d
}

// checkRedirect is the http.Client.CheckRedirect hook. Every hop must
// pass ValidateUpstreamURL under the request's allow-private policy —
// this closes the "public base-url redirects to 169.254.169.254" bypass.
func (d *Direct) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("provider-hub: stopped after 10 redirects")
	}
	allow := false
	if len(via) > 0 {
		allow = allowPrivateCtx(via[0].Context())
	}
	if _, err := config.ValidateUpstreamURL(req.URL.String(), allow, true); err != nil {
		return fmt.Errorf("provider-hub: redirect target refused by SSRF policy: %v", err)
	}
	return nil
}

// Do implements Upstream.
func (d *Direct) Do(ctx context.Context, req Request) (Response, error) {
	httpReq, err := newHTTPRequest(ctx, req)
	if err != nil {
		return Response{}, err
	}
	resp, err := d.Client.Do(httpReq)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return Response{}, fmt.Errorf("read upstream body: %w", err)
	}
	return Response{StatusCode: resp.StatusCode, Headers: map[string][]string(resp.Header), Body: body}, nil
}

// DoStream implements Upstream.
func (d *Direct) DoStream(ctx context.Context, req Request) (Stream, error) {
	httpReq, err := newHTTPRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := d.Client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	return &directStream{resp: resp}, nil
}

func newHTTPRequest(ctx context.Context, req Request) (*http.Request, error) {
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, req.URL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	for k, vs := range req.Headers {
		for _, v := range vs {
			httpReq.Header.Add(k, v)
		}
	}
	return httpReq, nil
}

// directStream adapts *http.Response to the Stream interface.
type directStream struct {
	resp *http.Response
	buf  []byte
}

func (s *directStream) StatusCode() int { return s.resp.StatusCode }

func (s *directStream) Headers() http.Header { return s.resp.Header }

func (s *directStream) Read() ([]byte, error) {
	if s.buf == nil {
		s.buf = make([]byte, 32*1024)
	}
	n, err := s.resp.Body.Read(s.buf)
	if n > 0 {
		out := make([]byte, n)
		copy(out, s.buf[:n])
		return out, err // payload may accompany io.EOF
	}
	return nil, err
}

func (s *directStream) Close() error { return s.resp.Body.Close() }
