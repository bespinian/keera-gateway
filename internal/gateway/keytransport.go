package gateway

import (
	"context"
	"io"
	"net/http"
	"sync"

	"github.com/bespinian/keera-gateway/internal/metrics"
	"github.com/bespinian/keera-gateway/internal/policy"
)

// keyTransport counts every call on the deployment's provider keys where it
// leaves the gateway: the calls, how they ended and their bytes. It sits
// below metering, so a bug that bills a call wrong, or a code path that bills
// nothing, does not hide the call from it. The alerts compare its counts with
// what was billed; see internal/metrics/alerts.yaml.
type keyTransport struct {
	next    http.RoundTripper
	metrics *metrics.Registry
}

type keyProviderKey struct{}

// onKeyAt marks a call as going out on the deployment's key at provider.
func onKeyAt(ctx context.Context, provider string) context.Context {
	return context.WithValue(ctx, keyProviderKey{}, provider)
}

// billedProvider is the provider m's calls are billed as, the label both
// sides of the comparison share.
func billedProvider(m policy.Model) string {
	if m.Billing != nil {
		return m.Billing.Provider
	}
	return m.Provider
}

func (t *keyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	provider, _ := req.Context().Value(keyProviderKey{}).(string)
	if provider == "" {
		provider = "unknown"
	}
	sent := max(req.ContentLength, 0)
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		// It may have reached the provider all the same.
		t.metrics.KeyCall(provider, "failed")
		t.metrics.KeyBytes(provider, sent, 0)
		return nil, err
	}
	t.metrics.KeyCall(provider, keyOutcome(resp.StatusCode))
	resp.Body = &countedBody{ReadCloser: resp.Body, done: func(received int64) {
		t.metrics.KeyBytes(provider, sent, received)
	}}
	return resp, nil
}

// keyOutcome is how a call on the deployment's key ended. Only an answered
// call is billed, so it is what the alerts compare with the bill lines.
func keyOutcome(status int) string {
	switch {
	case status < 300:
		return "answered"
	case status < 500:
		return "refused"
	}
	return "failed"
}

// countedBody counts the bytes read from an answer, and reports them once,
// when it is closed.
type countedBody struct {
	io.ReadCloser
	n    int64
	once sync.Once
	done func(n int64)
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	return n, err
}

func (b *countedBody) Close() error {
	b.once.Do(func() { b.done(b.n) })
	return b.ReadCloser.Close()
}
