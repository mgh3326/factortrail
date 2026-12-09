package autotrader

import (
	"context"
	"io"
	"net/http"
)

const RequestIDHeader = "X-Request-ID"

type requestTraceKey struct{}

type requestTrace struct {
	id   string
	wait func() func()
}

// WithRequestTrace supplies correlation and a wait timer to every AT client.
func WithRequestTrace(ctx context.Context, id string, wait func() func()) context.Context {
	return context.WithValue(ctx, requestTraceKey{}, requestTrace{id, wait})
}

type tracedTransport struct{ next http.RoundTripper }

func (t tracedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	trace, ok := req.Context().Value(requestTraceKey{}).(requestTrace)
	if !ok {
		return t.next.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	req.Header.Set(RequestIDHeader, trace.id)
	stop := trace.wait()
	defer stop()
	resp, err := t.next.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		resp.Body = timedBody{resp.Body, trace.wait}
	}
	return resp, err
}

type timedBody struct {
	io.ReadCloser
	wait func() func()
}

func (b timedBody) Read(dst []byte) (int, error) {
	defer b.wait()()
	return b.ReadCloser.Read(dst)
}
