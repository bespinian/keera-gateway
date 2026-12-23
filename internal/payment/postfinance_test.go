package payment

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var testKey = []byte("an application user's key")

// checkJWT verifies a request's token as PostFinance does, and returns what
// it claims.
func checkJWT(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		t.Fatalf("no bearer token: %q", r.Header.Get("Authorization"))
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	mac := hmac.New(sha256.New, testKey)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if got, _ := base64.RawURLEncoding.DecodeString(parts[2]); !hmac.Equal(got, mac.Sum(nil)) {
		t.Fatal("the signature does not verify")
	}
	var header, claims map[string]any
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	_ = json.Unmarshal(raw, &header)
	raw, _ = base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(raw, &claims)
	if header["alg"] != "HS256" || header["ver"] != float64(1) {
		t.Errorf("header = %v", header)
	}
	return claims
}

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(Settings{URL: srv.URL, SpaceID: 4711, UserID: "123456", AuthKey: testKey})
}

// Every request is signed for its own method and path, in the space it is for.
func TestARequestIsSignedForItsMethodAndPath(t *testing.T) {
	var body map[string]any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		claims := checkJWT(t, r)
		if claims["sub"] != "123456" || claims["requestMethod"] != "POST" ||
			claims["requestPath"] != "/api/v2.0/payment/transactions" {
			t.Errorf("claims = %v", claims)
		}
		if iat, _ := claims["iat"].(float64); time.Since(time.Unix(int64(iat), 0)) > time.Minute {
			t.Errorf("issued at %v", claims["iat"])
		}
		if r.Header.Get("Space") != "4711" {
			t.Errorf("space = %q", r.Header.Get("Space"))
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":42,"state":"PENDING","currency":"CHF"}`)
	})
	tx, err := c.Create(t.Context(), NewTransaction{
		Currency: "CHF", CustomerID: "org_1", MerchantReference: "pay_1",
		CompletionBehavior: "COMPLETE_IMMEDIATELY",
		LineItems: []LineItem{{
			Name: "Keera credit", Quantity: 1, Type: "PRODUCT",
			UniqueID: "credit", AmountIncludingTax: Amount(108_100_000),
			Taxes: []Tax{{Rate: Percent(810), Title: "VAT"}},
		}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if tx.ID != 42 || tx.State != "PENDING" {
		t.Errorf("transaction = %+v", tx)
	}
	item := body["lineItems"].([]any)[0].(map[string]any)
	tax := item["taxes"].([]any)[0].(map[string]any)
	if item["amountIncludingTax"] != 108.1 || tax["rate"] != 8.1 || body["customerId"] != "org_1" {
		t.Errorf("sent %v", body)
	}
}

func TestThePaymentPageIsReadAsText(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if claims := checkJWT(t, r); claims["requestPath"] != "/api/v2.0/payment/transactions/42/payment-page-url" {
			t.Errorf("path = %v", claims["requestPath"])
		}
		_, _ = io.WriteString(w, "https://checkout.postfinance.ch/s/4711/payment/transaction/pay/42")
	})
	u, err := c.PaymentPageURL(t.Context(), 42)
	if err != nil || u != "https://checkout.postfinance.ch/s/4711/payment/transaction/pay/42" {
		t.Errorf("url = %q, %v", u, err)
	}
}

func TestAPaymentPageThatIsNotHTTPSIsRefused(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "javascript:alert(1)")
	})
	if _, err := c.PaymentPageURL(t.Context(), 42); err == nil {
		t.Error("an address that is not https was handed out")
	}
}

func TestATransactionSaysWhetherItIsPaid(t *testing.T) {
	for state, want := range map[string][2]bool{
		"FULFILL": {true, false}, "COMPLETED": {false, false}, "PROCESSING": {false, false},
		"FAILED": {false, true}, "DECLINE": {false, true}, "VOIDED": {false, true},
	} {
		tx := Transaction{State: state}
		if tx.Paid() != want[0] || tx.Failed() != want[1] {
			t.Errorf("%s: paid %v failed %v, want %v", state, tx.Paid(), tx.Failed(), want)
		}
	}
}

func TestASavedCardIsShownByBrandAndLabel(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if claims := checkJWT(t, r); claims["requestPath"] != "/api/v2.0/payment/tokens/7/active-version" {
			t.Errorf("path = %v", claims["requestPath"])
		}
		_, _ = io.WriteString(w, `{"name":"•••• 4821","expiresOn":"2028-09-30T00:00:00Z",
			"paymentMethodBrand":{"name":{"de-CH":"Visa","en-US":"Visa"}}}`)
	})
	card, err := c.Card(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if card.Label != "Visa •••• 4821" || card.Expires.Year() != 2028 {
		t.Errorf("card = %+v", card)
	}
}

func TestAnInvoiceArrivesAsAPDF(t *testing.T) {
	pdf := []byte("%PDF-1.7\n" + strings.Repeat("x", 2<<20))
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if claims := checkJWT(t, r); claims["requestPath"] != "/api/v2.0/payment/transactions/42/invoice-document" {
			t.Errorf("path = %v", claims["requestPath"])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"title":    "Invoice 42",
			"mimeType": "application/pdf", "data": pdf,
		})
	})
	doc, err := c.InvoiceDocument(t.Context(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if string(doc) != string(pdf) {
		t.Errorf("document = %d bytes, want %d", len(doc), len(pdf))
	}
}

// Keera serves the document from its own origin, so only a PDF is passed on,
// never a page that runs script.
func TestAnInvoiceThatIsNotAPDFIsRefused(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mimeType": "text/html",
			"data":     []byte("<script>alert(1)</script>"),
		})
	})
	if _, err := c.InvoiceDocument(t.Context(), 42); err == nil {
		t.Error("a document that is not a PDF was handed out")
	}
}

func TestARefusalCarriesPostFinancesReason(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"code":"invalid_currency","message":"EUR is not enabled"}`)
	})
	_, err := c.Get(t.Context(), 1)
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Status != 422 || e.Code != "invalid_currency" ||
		!strings.Contains(err.Error(), "EUR is not enabled") {
		t.Errorf("err = %v", err)
	}
}

func TestAmountsAreWholeCentimes(t *testing.T) {
	for micros, want := range map[int64]string{
		100_000_000: "100.00", 108_100_000: "108.10", 50_000: "0.05", 1_234_567: "1.23",
		-20_000_000: "-20.00",
	} {
		if got := Amount(micros); string(got) != want {
			t.Errorf("Amount(%d) = %s, want %s", micros, got, want)
		}
	}
	if got := Percent(810); got != "8.1" {
		t.Errorf("Percent(810) = %s", got)
	}
}

// Only a request PostFinance read and refused is refused for good. A charge
// it turned away, or that may have gone through, is not the card's fault.
func TestOnlyARequestPostFinanceReadIsRefused(t *testing.T) {
	tests := []struct {
		status            int
		turnedAway, final bool
	}{
		{http.StatusBadRequest, false, true},
		{442, false, true},
		{http.StatusUnauthorized, true, false},
		{http.StatusForbidden, true, false},
		{http.StatusTooManyRequests, true, false},
		{http.StatusRequestTimeout, false, false},
		{http.StatusConflict, false, false},
		{http.StatusInternalServerError, false, false},
		{542, false, false},
	}
	for _, tt := range tests {
		e := &Error{Status: tt.status}
		if e.TurnedAway() != tt.turnedAway || e.Refused() != tt.final {
			t.Errorf("%d: turned away %v, refused %v; want %v, %v",
				tt.status, e.TurnedAway(), e.Refused(), tt.turnedAway, tt.final)
		}
	}
}

// Setting a billing address adds it, makes it the default, and only then
// removes the ones before it.
func TestSetBillingAddressReplacesTheOldOne(t *testing.T) {
	var calls []string
	var added map[string]any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"data":[
				{"id":5,"addressType":"BILLING","defaultAddress":true,"address":{"organizationName":"Old AG"}},
				{"id":6,"addressType":"SHIPPING","address":{"organizationName":"Warehouse"}}]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/addresses"):
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &added)
			_, _ = io.WriteString(w, `{"id":77}`)
		}
	})
	err := c.SetBillingAddress(t.Context(), 9, &Address{
		OrganizationName: "Acme AG", Country: "CH", SalesTaxNumber: "CHE-123.456.789 MWST",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /api/v2.0/customers/9/addresses",
		"POST /api/v2.0/customers/9/addresses",
		"POST /api/v2.0/customers/9/addresses/77/default",
		"DELETE /api/v2.0/customers/9/addresses/5",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls = %q", calls)
	}
	addr, _ := added["address"].(map[string]any)
	if added["addressType"] != "BILLING" || added["customer"] != float64(9) ||
		addr["organizationName"] != "Acme AG" || addr["salesTaxNumber"] != "CHE-123.456.789 MWST" {
		t.Errorf("added = %v", added)
	}
}

// The default billing address is the one read; a shipping address is not.
func TestBillingAddressReadsTheDefault(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[
			{"id":4,"addressType":"SHIPPING","defaultAddress":true,"address":{"organizationName":"Warehouse"}},
			{"id":5,"addressType":"BILLING","address":{"organizationName":"Old AG"}},
			{"id":7,"addressType":"BILLING","defaultAddress":true,"address":{"organizationName":"Acme AG"}}]}`)
	})
	a, err := c.BillingAddress(t.Context(), 9)
	if err != nil || a == nil || a.OrganizationName != "Acme AG" {
		t.Errorf("address = %+v, err = %v", a, err)
	}
}

// A customer is found by the id Keera gives it, the oldest first, and the
// search is signed with its query.
func TestFindCustomerSearchesByCustomerID(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		claims := checkJWT(t, r)
		if r.URL.Path != "/api/v2.0/customers/search" ||
			r.URL.Query().Get("query") != `customerId:"org_1"` ||
			r.URL.Query().Get("order") != "id:ASC" ||
			claims["requestPath"] != r.URL.RequestURI() {
			t.Errorf("searched %s, signed %v", r.URL.RequestURI(), claims["requestPath"])
		}
		_, _ = io.WriteString(w, `{"data":[{"id":41,"customerId":"org_1"}]}`)
	})
	if id, err := c.FindCustomer(t.Context(), "org_1"); err != nil || id != 41 {
		t.Errorf("id = %d, err = %v", id, err)
	}
	if _, err := c.FindCustomer(t.Context(), `org_1" OR id:1`); err == nil {
		t.Error("a quote in the id was searched for")
	}
}
