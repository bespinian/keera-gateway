package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/payment"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/secret"
	"github.com/bespinian/keera-gateway/internal/store"
)

// fakePostFinance is PostFinance Checkout's API, as far as Keera uses it.
type fakePostFinance struct {
	*httptest.Server
	mu      sync.Mutex
	next    int64
	created map[int64]payment.NewTransaction
	state   map[int64]payment.Transaction
	// charged is the state a charge on a saved card ends in.
	charged payment.Transaction
	deleted []int64
	// noInvoice makes PostFinance refuse every invoice document.
	noInvoice bool
	// chargeStatus, when set, is how PostFinance answers a charge on a saved
	// card instead of carrying it out.
	chargeStatus int
	// charges counts the charges asked for on saved cards.
	charges int
	// customers are the customer records, by id.
	customers map[int64]*fakeCustomer
	// down makes every customer call fail, as if PostFinance were away.
	down bool
}

type fakeCustomer struct {
	externalID string
	addresses  map[int64]payment.Address
	byDefault  int64
}

func newFakePostFinance(t *testing.T) *fakePostFinance {
	f := &fakePostFinance{
		next: 100, created: map[int64]payment.NewTransaction{},
		state: map[int64]payment.Transaction{}, charged: payment.Transaction{State: "FULFILL"},
		customers: map[int64]*fakeCustomer{},
	}
	mux := http.NewServeMux()
	const base = "/api/v2.0/payment"
	mux.HandleFunc("POST "+base+"/transactions", func(w http.ResponseWriter, r *http.Request) {
		var in payment.NewTransaction
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("decoding a transaction: %v", err)
		}
		f.mu.Lock()
		f.next++
		id := f.next
		f.created[id] = in
		var amount float64
		for _, item := range in.LineItems {
			v, _ := item.AmountIncludingTax.Float64()
			amount += v
		}
		tx := payment.Transaction{
			ID: id, State: "PENDING", Currency: in.Currency,
			AuthorizationAmount: amount,
		}
		f.state[id] = tx
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(tx)
	})
	mux.HandleFunc("GET "+base+"/transactions/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(f.get(r))
	})
	mux.HandleFunc("GET "+base+"/transactions/{id}/payment-page-url", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "https://checkout.postfinance.ch/pay/%d", f.get(r).ID)
	})
	mux.HandleFunc("POST "+base+"/transactions/{id}/process-without-interaction",
		func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			f.charges++
			if f.chargeStatus != 0 {
				f.mu.Unlock()
				w.WriteHeader(f.chargeStatus)
				return
			}
			tx := f.state[pathID(r)]
			tx.State, tx.UserFailureMessage = f.charged.State, f.charged.UserFailureMessage
			f.state[tx.ID] = tx
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(tx)
		})
	mux.HandleFunc("GET "+base+"/transactions/{id}/invoice-document", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		refuse := f.noInvoice
		f.mu.Unlock()
		if refuse {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"title": "Invoice", "mimeType": "application/pdf",
			"data": []byte(fmt.Sprintf("%%PDF-1.7 invoice of %d", pathID(r))),
		})
	})
	mux.HandleFunc("GET "+base+"/tokens/{id}/active-version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"•••• 4821","expiresOn":"2028-09-30T00:00:00Z",
			"paymentMethodBrand":{"name":{"en-US":"Visa"}}}`))
	})
	mux.HandleFunc("DELETE "+base+"/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.deleted = append(f.deleted, pathID(r))
		f.mu.Unlock()
	})
	f.customerAPI(t, mux)
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// customerAPI serves the customer records and their addresses.
func (f *fakePostFinance) customerAPI(t *testing.T, mux *http.ServeMux) {
	const base = "/api/v2.0/customers"
	// customer takes the lock and finds the record the path names. It
	// answers for a PostFinance that is down or a record that is not there.
	customer := func(w http.ResponseWriter, r *http.Request) (*fakeCustomer, bool) {
		f.mu.Lock()
		if f.down {
			f.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return nil, false
		}
		if r.PathValue("customer") == "" {
			return nil, true
		}
		id, _ := strconv.ParseInt(r.PathValue("customer"), 10, 64)
		c, ok := f.customers[id]
		if !ok {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
		}
		return c, ok
	}
	mux.HandleFunc("POST "+base, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := customer(w, r); !ok {
			return
		}
		defer f.mu.Unlock()
		var in payment.NewCustomer
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.next++
		f.customers[f.next] = &fakeCustomer{externalID: in.CustomerID, addresses: map[int64]payment.Address{}}
		_ = json.NewEncoder(w).Encode(map[string]int64{"id": f.next})
	})
	mux.HandleFunc("GET "+base+"/search", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := customer(w, r); !ok {
			return
		}
		defer f.mu.Unlock()
		want, ok := strings.CutPrefix(r.URL.Query().Get("query"), `customerId:"`)
		want, quoted := strings.CutSuffix(want, `"`)
		if !ok || !quoted || r.URL.Query().Get("order") != "id:ASC" {
			t.Errorf("a search for %q", r.URL.RawQuery)
		}
		var data []map[string]any
		for _, id := range slices.Sorted(maps.Keys(f.customers)) {
			if f.customers[id].externalID == want {
				data = append(data, map[string]any{"id": id, "customerId": want})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	mux.HandleFunc("DELETE "+base+"/{customer}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := customer(w, r); !ok {
			return
		}
		defer f.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("customer"), 10, 64)
		delete(f.customers, id)
	})
	mux.HandleFunc("GET "+base+"/{customer}/addresses", func(w http.ResponseWriter, r *http.Request) {
		c, ok := customer(w, r)
		if !ok {
			return
		}
		defer f.mu.Unlock()
		var data []map[string]any
		for id, a := range c.addresses {
			data = append(data, map[string]any{
				"id": id, "addressType": "BILLING", "defaultAddress": id == c.byDefault, "address": a,
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	mux.HandleFunc("POST "+base+"/{customer}/addresses", func(w http.ResponseWriter, r *http.Request) {
		c, ok := customer(w, r)
		if !ok {
			return
		}
		defer f.mu.Unlock()
		var in struct {
			Type    string          `json:"addressType"`
			Address payment.Address `json:"address"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Type != "BILLING" {
			t.Errorf("an address of type %q: %v", in.Type, err)
		}
		f.next++
		c.addresses[f.next] = in.Address
		_ = json.NewEncoder(w).Encode(map[string]int64{"id": f.next})
	})
	mux.HandleFunc("POST "+base+"/{customer}/addresses/{id}/default", func(w http.ResponseWriter, r *http.Request) {
		c, ok := customer(w, r)
		if !ok {
			return
		}
		defer f.mu.Unlock()
		c.byDefault = pathID(r)
	})
	mux.HandleFunc("DELETE "+base+"/{customer}/addresses/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := customer(w, r)
		if !ok {
			return
		}
		defer f.mu.Unlock()
		delete(c.addresses, pathID(r))
	})
}

// record is a copy of the customer record PostFinance holds for an
// organisation, nil for none.
func (f *fakePostFinance) record(orgID string) *fakeCustomer {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.customers {
		if c.externalID == orgID {
			copied := *c
			return &copied
		}
	}
	return nil
}

// customerFromPayments is the record PostFinance may make by itself when a
// payment names a customer id.
func (f *fakePostFinance) customerFromPayments(orgID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.customers[f.next] = &fakeCustomer{externalID: orgID, addresses: map[int64]payment.Address{}}
}

func (f *fakePostFinance) records() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.customers)
}

func (f *fakePostFinance) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (f *fakePostFinance) get(r *http.Request) payment.Transaction {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state[pathID(r)]
}

// pay marks a transaction paid, with a saved card if token is not zero.
func (f *fakePostFinance) pay(id, token int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tx := f.state[id]
	tx.State = "FULFILL"
	if token != 0 {
		tx.Token = &struct {
			ID int64 `json:"id"`
		}{token}
	}
	f.state[id] = tx
}

func (f *fakePostFinance) last() (int64, payment.NewTransaction) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.next, f.created[f.next]
}

// paymentServer is a control server on a deployment that takes payments.
func paymentServer(ctx context.Context, t *testing.T, st *store.Store, pf *fakePostFinance) (*Server, *registry.Registry) {
	t.Helper()
	box, err := secret.New("a-secret-key-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.New(ctx, st, registry.Options{
		Secrets: box, Platform: testPlatform,
		Prepaid: true,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, reg, nil, nil, Options{
		OperatorKey: testOperatorKey, Secrets: box, Platform: testPlatform,
		PublicURL: "https://keera.example",
		Payments: &Payments{
			Client: payment.New(payment.Settings{
				URL: pf.URL, SpaceID: 4711, UserID: "1",
				AuthKey: []byte("key"),
			}),
			VATBP: 810,
		},
	}, slog.New(slog.DiscardHandler))
	return s, reg
}

func webhook(s *Server, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.postFinanceWebhook(w, httptest.NewRequest(http.MethodPost,
		httpx.ControlPrefix+"/billing/postfinance", strings.NewReader(body)))
	return w
}

func transactionChanged(id int64) string {
	return fmt.Sprintf(`{"eventId":1,"entityId":%d,"listenerEntityTechnicalName":"Transaction",
		"spaceId":4711,"webhookListenerId":2,"timestamp":"2026-10-08T10:00:00+0000"}`, id)
}

type accountView struct {
	Payments bool                `json:"payments"`
	Account  store.CreditAccount `json:"account"`
	Recent   []store.Payment     `json:"recent"`
}

func readAccount(t *testing.T, s *Server) accountView {
	t.Helper()
	w := invoke(s.creditAccount, admin("org_1"), http.MethodGet, "/v1/billing/account", "")
	if w.Code != http.StatusOK {
		t.Fatalf("account: %d %s", w.Code, w.Body)
	}
	var v accountView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// topUp pays CHF 100 on the payment page, saving the card, and returns the
// transaction.
func topUp(t *testing.T, s *Server, pf *fakePostFinance) int64 {
	t.Helper()
	w := invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":100000000,"save_card":true}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("top-up: %d %s", w.Code, w.Body)
	}
	id, _ := pf.last()
	pf.pay(id, 7)
	if w := webhook(s, transactionChanged(id)); w.Code != http.StatusOK {
		t.Fatalf("webhook: %d %s", w.Code, w.Body)
	}
	return id
}

func TestATopUpIsCreditedOnceWhenPostFinanceSaysItIsPaid(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, reg := paymentServer(ctx, t, st, pf)

	if _, err := reg.Budgets().HoldCredit("org_1", 0); err == nil {
		t.Fatal("an organisation that never paid may use the deployment's keys")
	}
	w := invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":100000000,"save_card":true}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	var started struct {
		URL     string        `json:"url"`
		Payment store.Payment `json:"payment"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &started)
	id, sent := pf.last()
	if started.URL != fmt.Sprintf("https://checkout.postfinance.ch/pay/%d", id) {
		t.Errorf("url = %q", started.URL)
	}
	// CHF 100 plus 8.1% VAT and a fee of CHF 1.73, for this organisation,
	// saving the card, and back to the panel afterwards.
	if len(sent.LineItems) != 2 || string(sent.LineItems[0].AmountIncludingTax) != "108.10" ||
		string(sent.LineItems[1].AmountIncludingTax) != "1.73" || sent.Currency != "CHF" ||
		sent.CustomerID != "org_1" || sent.TokenizationMode != payment.SaveCard ||
		sent.SuccessURL != "https://keera.example/billing?payment="+started.Payment.ID ||
		sent.MerchantReference != started.Payment.ID {
		t.Errorf("transaction = %+v", sent)
	}
	if v := readAccount(t, s); v.Account.BalanceMicros != 0 || v.Recent[0].State != store.PaymentPending {
		t.Errorf("credited before it was paid: %+v", v)
	}

	pf.pay(id, 7)
	for range 2 {
		if w := webhook(s, transactionChanged(id)); w.Code != http.StatusOK {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
	}
	v := readAccount(t, s)
	if v.Account.BalanceMicros != 100_000_000 || v.Account.Card == nil ||
		v.Account.Card.Label != "Visa •••• 4821" || v.Recent[0].State != store.PaymentPaid {
		t.Errorf("account = %+v", v)
	}
	if _, err := reg.Budgets().HoldCredit("org_1", 0); err != nil {
		t.Errorf("refused after paying: %v", err)
	}
}

// The webhook proves nothing, so it is only acted on for a pending payment
// of this deployment's space, and then only after reading the transaction.
func TestAWebhookOnlySaysWhatToReadBack(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":50000000}`)
	id, _ := pf.last()

	// Claimed paid, but PostFinance says it is still pending.
	webhook(s, transactionChanged(id))
	other := strings.Replace(transactionChanged(id), `"spaceId":4711`, `"spaceId":1`, 1)
	pf.pay(id, 0)
	for _, body := range []string{other, transactionChanged(999), `{"listenerEntityTechnicalName":"Refund"}`} {
		if w := webhook(s, body); w.Code != http.StatusOK {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
	if v := readAccount(t, s); v.Account.BalanceMicros != 50_000_000 {
		// Reading the account settles a recent payment by itself.
		t.Errorf("balance = %d", v.Account.BalanceMicros)
	}
	if w := webhook(s, "not json"); w.Code != http.StatusBadRequest {
		t.Errorf("garbage: %d", w.Code)
	}
}

// A top-up left open on the payment page is not looked up after a day, but
// stays pending, so paying it later still adds the credit.
func TestATopUpPaidLateIsStillCredited(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":20000000}`)
	id, _ := pf.last()
	s.settlePending(ctx, time.Now().Add(25*time.Hour))
	pf.pay(id, 0)
	if w := webhook(s, transactionChanged(id)); w.Code != http.StatusOK {
		t.Fatalf("webhook: %d", w.Code)
	}
	if a, _ := st.CreditAccount(ctx, "org_1"); a.BalanceMicros != 20_000_000 {
		t.Errorf("balance = %d, want CHF 20.00", a.BalanceMicros)
	}
}

// An automatic top-up still open after a day is given up on, so the next can
// be tried once someone looks. If PostFinance takes the money after all, the
// credit is added.
func TestAnAutomaticTopUpGivenUpOnIsCreditedIfPaidLater(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	topUp(t, s, pf)
	if w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":200000000,"topup_micros":200000000}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	pf.mu.Lock()
	pf.charged = payment.Transaction{State: "PROCESSING"}
	pf.mu.Unlock()
	s.topUpDue(ctx)
	id, _ := pf.last()

	s.settlePending(ctx, time.Now().Add(25*time.Hour))
	if a, _ := st.CreditAccount(ctx, "org_1"); a.TopUpError == "" || a.BalanceMicros != 100_000_000 {
		t.Fatalf("account = %+v, want the top-up given up on", a)
	}
	pf.pay(id, 0)
	for range 2 {
		if w := webhook(s, transactionChanged(id)); w.Code != http.StatusOK {
			t.Fatalf("webhook: %d", w.Code)
		}
	}
	if a, _ := st.CreditAccount(ctx, "org_1"); a.TopUpError != "" || a.BalanceMicros != 300_000_000 {
		t.Errorf("account = %+v, want CHF 300.00 credited once and the top-up working again", a)
	}
}

func TestAPaymentWhoseWebhookWasLostIsSettledAnyway(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":20000000}`)
	id, _ := pf.last()
	pf.pay(id, 0)
	s.settlePending(ctx, time.Now().Add(2*time.Minute))
	a, _ := st.CreditAccount(ctx, "org_1")
	if a.BalanceMicros != 20_000_000 {
		t.Errorf("balance = %d, want CHF 20.00", a.BalanceMicros)
	}
}

// Below its threshold, an account is charged on its saved card, at most once
// every ten minutes; once the card is declined, it is not tried again until
// someone acts.
func TestAnAccountThatRanLowIsToppedUpFromTheSavedCard(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	topUp(t, s, pf)
	w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":200000000,"topup_micros":200000000}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}

	s.topUpDue(ctx)
	id, sent := pf.last()
	if sent.Token != 7 || sent.CustomersPresence != "NOT_PRESENT" ||
		string(sent.LineItems[0].AmountIncludingTax) != "216.20" {
		t.Errorf("transaction %d = %+v", id, sent)
	}
	if a, _ := st.CreditAccount(ctx, "org_1"); a.BalanceMicros != 300_000_000 {
		t.Errorf("balance = %d, want CHF 300.00", a.BalanceMicros)
	}

	// Far below zero, say by a burst of traffic: no run of charges follows.
	if _, err := st.Grant(ctx, store.Payment{
		ID: "pay_burst", OrgID: "org_1",
		AmountMicros: -1_000_000_000, Actor: "test", Note: "burst",
	}); err != nil {
		t.Fatal(err)
	}
	s.topUpDue(ctx)
	if again, _ := pf.last(); again != id {
		t.Fatal("charged again within ten minutes")
	}

	ageAutoTopUps := func() {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `UPDATE payments SET ts = ts - interval '11 minutes'
			WHERE kind = 'auto'`); err != nil {
			t.Fatal(err)
		}
	}
	ageAutoTopUps()
	pf.mu.Lock()
	pf.charged = payment.Transaction{State: "DECLINE", UserFailureMessage: "The card was declined."}
	pf.mu.Unlock()
	s.topUpDue(ctx)
	a, _ := st.CreditAccount(ctx, "org_1")
	if a.TopUpError != "The card was declined." || a.BalanceMicros != -700_000_000 {
		t.Errorf("account = %+v", a)
	}
	before, _ := pf.last()
	ageAutoTopUps()
	s.topUpDue(ctx)
	if after, _ := pf.last(); after != before {
		t.Error("a declined card was charged again")
	}
}

func TestATopUpSmallerThanItsThresholdIsRefused(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":200000000,"topup_micros":50000000}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d: %s", w.Code, w.Body)
	}
	// Large amounts fit too.
	w = invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":5000000000,"topup_micros":10000000000}`)
	if w.Code != http.StatusOK {
		t.Errorf("CHF 10,000: %d %s", w.Code, w.Body)
	}
}

// A payment method PostFinance cannot save is paid all the same, and the
// payment says the card was not saved.
func TestAPaymentThatSavedNoCardSaysSo(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":20000000,"save_card":true}`)
	id, _ := pf.last()
	pf.pay(id, 0)
	webhook(s, transactionChanged(id))
	v := readAccount(t, s)
	if v.Account.BalanceMicros != 20_000_000 || v.Account.Card != nil ||
		!strings.Contains(v.Recent[0].Note, "cannot be saved") {
		t.Errorf("account = %+v, payment = %+v", v.Account, v.Recent[0])
	}
}

func TestForgettingTheCardForgetsItAtPostFinance(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	topUp(t, s, pf)
	if w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":200000000,"topup_micros":200000000}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	if w := invoke(s.forgetCard, admin("org_1"), http.MethodDelete, "/v1/billing/account/card", ""); w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	// The automatic top-up stops with it, and a new card does not start it.
	if a, _ := st.CreditAccount(ctx, "org_1"); a.Card != nil || a.TopUpMicros != 0 {
		t.Errorf("account = %+v", a)
	}
	if len(pf.deleted) != 1 || pf.deleted[0] != 7 {
		t.Errorf("deleted at PostFinance: %v", pf.deleted)
	}
}

func TestWhoMayDoWhatWithCredit(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, reg := paymentServer(ctx, t, st, pf)

	tests := []struct {
		name string
		w    *httptest.ResponseRecorder
		want int
	}{
		{"a member cannot pay", invoke(s.createTopUp, member("org_1"), http.MethodPost,
			"/v1/billing/topups", `{"amount_micros":100000000}`), http.StatusForbidden},
		{"a member cannot read the account", invoke(s.creditAccount, member("org_1"),
			http.MethodGet, "/v1/billing/account", ""), http.StatusForbidden},
		{
			"another organisation's admin cannot pay for it", invoke(s.createTopUp, admin("org_2"),
				http.MethodPost, "/v1/billing/topups?org_id=org_1", `{"amount_micros":100000000}`),
			http.StatusForbidden,
		},
		{"too little", invoke(s.createTopUp, admin("org_1"), http.MethodPost,
			"/v1/billing/topups", `{"amount_micros":500000}`), http.StatusBadRequest},
		{"half a centime", invoke(s.createTopUp, admin("org_1"), http.MethodPost,
			"/v1/billing/topups", `{"amount_micros":10005000}`), http.StatusBadRequest},
		{
			"an admin cannot grant", invoke(s.grantCredit, admin("org_1"), http.MethodPost,
				"/v1/billing/grants", `{"org_id":"org_1","amount_micros":1000000,"note":"x"}`),
			http.StatusForbidden,
		},
		{"an admin cannot bill by invoice", invoke(s.updateCreditAccount, admin("org_1"),
			http.MethodPatch, "/v1/billing/account", `{"invoiced":true}`), http.StatusForbidden},
		{"a grant needs a reason", invoke(s.grantCredit, operator(), http.MethodPost,
			"/v1/billing/grants", `{"org_id":"org_1","amount_micros":1000000}`), http.StatusBadRequest},
		{
			"a grant needs an organisation", invoke(s.grantCredit, operator(), http.MethodPost,
				"/v1/billing/grants", `{"org_id":"org_nope","amount_micros":1000000,"note":"x"}`),
			http.StatusNotFound,
		},
		{
			"an operator grants", invoke(s.grantCredit, operator(), http.MethodPost,
				"/v1/billing/grants", `{"org_id":"org_1","amount_micros":25000000,"note":"trial"}`),
			http.StatusCreated,
		},
	}
	for _, tt := range tests {
		if tt.w.Code != tt.want {
			t.Errorf("%s: %d, want %d: %s", tt.name, tt.w.Code, tt.want, tt.w.Body)
		}
	}
	if _, err := reg.Budgets().HoldCredit("org_1", 0); err != nil {
		t.Errorf("refused after a grant: %v", err)
	}
	if _, err := st.CreateOrg(ctx, store.Org{ID: "org_2", Name: "Another Bank"}, store.OrgTemplate{}); err != nil {
		t.Fatal(err)
	}
	w := invoke(s.updateCreditAccount, operator(), http.MethodPatch,
		"/v1/billing/account?org_id=org_2", `{"invoiced":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("invoiced: %d %s", w.Code, w.Body)
	}
	if _, err := reg.Budgets().HoldCredit("org_2", 0); err != nil {
		t.Errorf("an organisation billed by invoice was refused: %v", err)
	}
}

func receipt(s *Server, p *authn.Principal, paymentID string) *httptest.ResponseRecorder {
	return invoke(s.paymentReceipt, p, http.MethodGet, "/v1/billing/payments/"+paymentID+"/receipt", "")
}

func TestAPaidPaymentHasPostFinancesInvoiceAsItsReceipt(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	tx := topUp(t, s, pf)
	paid, err := st.PaymentByTransaction(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}

	w := receipt(s, admin("org_1"), paid.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("receipt: %d %s", w.Code, w.Body)
	}
	if got := w.Body.String(); got != fmt.Sprintf("%%PDF-1.7 invoice of %d", tx) {
		t.Errorf("body = %q", got)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Errorf("content type = %q", ct)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") ||
		!strings.Contains(cd, paid.ID+".pdf") {
		t.Errorf("disposition = %q", cd)
	}
	if w := receipt(s, operator(), paid.ID); w.Code != http.StatusOK {
		t.Errorf("an operator: %d %s", w.Code, w.Body)
	}

	g := invoke(s.grantCredit, operator(), http.MethodPost, "/v1/billing/grants",
		`{"org_id":"org_1","amount_micros":25000000,"note":"trial"}`)
	var grant store.Payment
	_ = json.Unmarshal(g.Body.Bytes(), &grant)
	pf.mu.Lock()
	pf.noInvoice = true
	pf.mu.Unlock()
	tests := []struct {
		name string
		w    *httptest.ResponseRecorder
		want int
	}{
		{"a member", receipt(s, member("org_1"), paid.ID), http.StatusForbidden},
		{"another organisation's admin", receipt(s, admin("org_2"), paid.ID), http.StatusNotFound},
		{"no such payment", receipt(s, admin("org_1"), "pay_nope"), http.StatusNotFound},
		{"a grant", receipt(s, admin("org_1"), grant.ID), http.StatusConflict},
		{"PostFinance has none", receipt(s, admin("org_1"), paid.ID), http.StatusBadGateway},
	}
	for _, tt := range tests {
		if tt.w.Code != tt.want {
			t.Errorf("%s: %d, want %d: %s", tt.name, tt.w.Code, tt.want, tt.w.Body)
		}
	}
}

func TestWithoutPaymentsTheAccountSaysSo(t *testing.T) {
	st, ctx := routerStore(t)
	s := platformServer(ctx, t, st)
	w := invoke(s.creditAccount, admin("org_1"), http.MethodGet, "/v1/billing/account", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"payments":false`) {
		t.Errorf("account: %d %s", w.Code, w.Body)
	}
	if w := invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":100000000}`); w.Code != http.StatusNotImplemented {
		t.Errorf("top-up: %d %s", w.Code, w.Body)
	}
}

func TestTheFeeIsEighteenCentimesPlusAPercentageOfAtLeastTwentyCentimes(t *testing.T) {
	for micros, want := range map[int64]int64{
		10_000_000:     380_000,     // 0.155 is below the least
		12_900_000:     380_000,     // 0.19995
		20_000_000:     490_000,     // 0.31
		33_000_000:     690_000,     // 0.5115 rounds down
		33_300_000:     700_000,     // 0.51615 rounds up
		100_000_000:    1_730_000,   // 1.55
		10_000_000_000: 155_180_000, // 155
	} {
		if got := feeOn(micros); got != want {
			t.Errorf("feeOn(%d) = %d, want %d", micros, got, want)
		}
	}
}

// A charge of a saved card that never reached PostFinance is sent again by
// the next round, rather than given up on a day later. A payment on the
// payment page is never charged.
func TestAChargeThatNeverReachedPostFinanceIsSentAgain(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	topUp(t, s, pf)
	if w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":200000000,"topup_micros":200000000}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	pf.mu.Lock()
	pf.chargeStatus = http.StatusBadGateway
	pf.mu.Unlock()
	s.topUpDue(ctx)
	if a, _ := st.CreditAccount(ctx, "org_1"); a.BalanceMicros != 100_000_000 {
		t.Fatalf("balance = %d, want the top-up still pending", a.BalanceMicros)
	}

	pf.mu.Lock()
	pf.chargeStatus = 0
	pf.mu.Unlock()
	invoke(s.createTopUp, admin("org_1"), http.MethodPost, "/v1/billing/topups",
		`{"amount_micros":20000000}`)
	s.settlePending(ctx, time.Now().Add(2*time.Minute))
	if a, _ := st.CreditAccount(ctx, "org_1"); a.TopUpError != "" || a.BalanceMicros != 300_000_000 {
		t.Errorf("account = %+v, want CHF 300.00 and no error", a)
	}
	pf.mu.Lock()
	defer pf.mu.Unlock()
	if pf.charges != 2 {
		t.Errorf("charges = %d, want the top-up charged twice and nothing else", pf.charges)
	}
}

// A top-up listed before another replica made it is not made again.
func TestAnAutomaticTopUpListedBeforeAnotherReplicaMadeItIsNotMadeAgain(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	topUp(t, s, pf)
	if w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"topup_below_micros":200000000,"topup_micros":200000000}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	stale, err := st.DueTopUps(ctx, 20)
	if err != nil || len(stale) != 1 {
		t.Fatalf("due = %+v, %v", stale, err)
	}
	s.topUpDue(ctx)
	first, _ := pf.last()

	s.autoTopUp(ctx, stale[0])
	if again, _ := pf.last(); again != first {
		t.Error("the card was charged twice")
	}
}
