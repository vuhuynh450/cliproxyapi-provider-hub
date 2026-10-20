package upstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
)

// Direct implements Upstream over a plain net/http client. It exists for
// out-of-host smoke tests and as a last-resort fallback; production traffic
// goes through HostHTTP so host transport policy applies.
type Direct struct {
	Client *http.Client
}

// NewDirect wraps client (a zero-value http.Client when nil).
func NewDirect(client *http.Client) *Direct {
	if client == nil {
		client = &http.Client{}
	}
	return &Direct{Client: client}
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
