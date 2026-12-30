package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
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
//
// It also refuses a call that carries no open billing record: see toBill.
type keyTransport struct {
	next    http.RoundTripper
	metrics *metrics.Registry
	log     *slog.Logger
}

type (
	keyProviderKey struct{}
	billKey        struct{}
)

// errUnbilled is the error of a call on the deployment's key that no billing
// record was open for.
var errUnbilled = errors.New("the gateway would not bill this call on the deployment's key, " +
	"so it did not send it")

// toBill opens the billing record a call on the deployment's key fills. Only
// code that bills what it sends opens one: the answer to a request, a
// filter's or route step's question, a check. The transport refuses a call
// without one, so a code path that forgets to bill fails in testing rather
// than going out for free.
func toBill(ctx context.Context) context.Context {
	return context.WithValue(ctx, billKey{}, true)
}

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
	if billing, _ := req.Context().Value(billKey{}).(bool); !billing {
		t.metrics.KeyCall(provider, "unbilled")
		t.log.Error("a call on the deployment's key had no billing record, so it was not sent; "+
			"this is a bug", "provider", provider, "url", req.URL.Redacted())
		return nil, errUnbilled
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
