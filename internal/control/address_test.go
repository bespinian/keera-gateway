package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/payment"
	"github.com/bespinian/keera-gateway/internal/store"
)

const acmeAddress = `{"name":" Acme AG ","street":"Bahnhofstrasse 1","postcode":"8001",
	"city":"Zürich","country":"ch","vat_number":"CHE-123.456.789 MWST"}`

var acmeForPostFinance = payment.Address{
	OrganizationName: "Acme AG", Street: "Bahnhofstrasse 1", Postcode: "8001", City: "Zürich",
	Country: "CH", SalesTaxNumber: "CHE-123.456.789 MWST",
}

func setAddress(t *testing.T, s *Server, body string) store.CreditAccount {
	t.Helper()
	w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account", body)
	if w.Code != http.StatusOK {
		t.Fatalf("setting the address: %d %s", w.Code, w.Body)
	}
	var a store.CreditAccount
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// keptAnywhere says whether Keera's database holds the address anywhere,
// the audit log included. It should not: PostFinance holds it.
func keptAnywhere(t *testing.T, st *store.Store) bool {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM audit_log WHERE detail::text LIKE '%Bahnhofstrasse%') +
		(SELECT count(*) FROM credit_accounts a WHERE row_to_json(a)::text LIKE '%Bahnhofstrasse%')`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestABillingAddressLivesAtPostFinance(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	a := setAddress(t, s, `{"billing_address":`+acmeAddress+`}`)
	if a.BillingAddress == nil || a.BillingAddress.Name != "Acme AG" || a.BillingAddress.Country != "CH" {
		t.Errorf("address = %+v", a.BillingAddress)
	}
	rec := pf.record("org_1")
	if rec == nil || len(rec.addresses) != 1 || rec.addresses[rec.byDefault] != acmeForPostFinance {
		t.Fatalf("PostFinance holds %+v", rec)
	}
	if keptAnywhere(t, st) {
		t.Error("Keera's database holds the address")
	}
	if got := readAccount(t, s).Account.BillingAddress; got == nil || got.Street != "Bahnhofstrasse 1" {
		t.Errorf("the account reads %+v", got)
	}
	// A new address replaces the old one in the same record.
	setAddress(t, s, `{"billing_address":{"name":"Acme AG","street":"Seestrasse 2",
		"postcode":"6003","city":"Luzern","country":"CH"}}`)
	again := pf.record("org_1")
	if len(again.addresses) != 1 || again.addresses[again.byDefault].Street != "Seestrasse 2" ||
		pf.records() != 1 {
		t.Errorf("PostFinance holds %+v in %d records", again, pf.records())
	}

	// Changing the top-up leaves the address alone; null removes it.
	setAddress(t, s, `{"topup_below_micros":0,"topup_micros":0}`)
	if got := readAccount(t, s).Account.BillingAddress; got == nil {
		t.Error("the address went with a change that did not name it")
	}
	setAddress(t, s, `{"billing_address":null}`)
	if rec := pf.record("org_1"); len(rec.addresses) != 0 {
		t.Errorf("PostFinance still holds %+v", rec.addresses)
	}
	if got := readAccount(t, s).Account.BillingAddress; got != nil {
		t.Errorf("the account reads %+v", got)
	}
}

// Saving waits for PostFinance: when it is away, nothing changes and the
// person is told.
func TestAnAddressPostFinanceCannotTakeChangesNothing(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	setAddress(t, s, `{"billing_address":`+acmeAddress+`}`)
	pf.setDown(true)
	w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account",
		`{"billing_address":null}`)
	if w.Code != http.StatusBadGateway {
		t.Errorf("status = %d %s", w.Code, w.Body)
	}
	if a := readAccount(t, s).Account; a.BillingAddress != nil || a.AddressError == "" {
		t.Errorf("with PostFinance away the account reads %+v", a)
	}
	pf.setDown(false)
	if rec := pf.record("org_1"); rec.addresses[rec.byDefault] != acmeForPostFinance {
		t.Errorf("PostFinance holds %+v", rec)
	}
}

// PostFinance may already hold a record for the organisation, made from its
// payments. The address goes there rather than into a second one.
func TestTheRecordPaymentsMadeIsUsed(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	pf.customerFromPayments("org_1")
	if got := readAccount(t, s).Account; got.BillingAddress != nil || got.AddressError != "" {
		t.Errorf("a record without an address reads %+v", got)
	}

	setAddress(t, s, `{"billing_address":`+acmeAddress+`}`)
	if pf.records() != 1 {
		t.Errorf("%d records, want the one there was", pf.records())
	}
	if rec := pf.record("org_1"); rec.addresses[rec.byDefault] != acmeForPostFinance {
		t.Errorf("PostFinance holds %+v", rec)
	}
}

// PostFinance does not put the customer record's address on a payment by
// itself, so every payment carries it, read from the record just before.
func TestEveryPaymentCarriesTheBillingAddress(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	topUp(t, s, pf)
	if _, sent := pf.last(); sent.BillingAddress != nil {
		t.Errorf("a payment without an address sent %+v", sent.BillingAddress)
	}

	setAddress(t, s, `{"billing_address":`+acmeAddress+`}`)
	topUp(t, s, pf)
	if _, sent := pf.last(); sent.BillingAddress == nil || *sent.BillingAddress != acmeForPostFinance {
		t.Errorf("the payment is made out to %+v", sent.BillingAddress)
	}

	// A change shows on the next payment.
	setAddress(t, s, `{"billing_address":{"name":"Acme AG","street":"Seestrasse 2",
		"postcode":"6003","city":"Luzern","country":"CH"}}`)
	topUp(t, s, pf)
	if _, sent := pf.last(); sent.BillingAddress == nil || sent.BillingAddress.Street != "Seestrasse 2" {
		t.Errorf("the payment is made out to %+v", sent.BillingAddress)
	}

	// A charge of the saved card, with nobody on the payment page, too.
	setAddress(t, s, `{"topup_below_micros":500000000,"topup_micros":500000000}`)
	s.CheckPayments(ctx)
	if _, sent := pf.last(); sent.CustomersPresence != "NOT_PRESENT" ||
		sent.BillingAddress == nil || sent.BillingAddress.Street != "Seestrasse 2" {
		t.Errorf("the automatic top-up = %+v", sent)
	}
}

// With PostFinance's customer records away, a payment still goes ahead,
// without an address.
func TestAPaymentDoesNotWaitForTheAddress(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	setAddress(t, s, `{"billing_address":`+acmeAddress+`}`)
	pf.setDown(true)
	topUp(t, s, pf)
	if _, sent := pf.last(); sent.BillingAddress != nil {
		t.Errorf("sent %+v", sent.BillingAddress)
	}
}

// An address change comes alone and spelt right. Otherwise nothing changes,
// here or at PostFinance.
func TestAnAddressChangeIsRefusedUnlessItIsExact(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	for name, body := range map[string]string{
		"with another setting": `{"billing_address":` + acmeAddress + `,"topup_below_micros":0,"topup_micros":0}`,
		"with a misspelt line": `{"billing_address":{"name":"Acme AG","street":"Bahnhofstrasse 1",
			"postcode":"8001","city":"Zürich","country":"CH","vat":"CHE-123.456.789 MWST"}}`,
		"that is not an object": `{"billing_address":"Bahnhofstrasse 1, 8001 Zürich"}`,
	} {
		w := invoke(s.updateCreditAccount, admin("org_1"), http.MethodPatch, "/v1/billing/account", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d %s", name, w.Code, w.Body)
		}
	}
	if pf.records() != 0 {
		t.Errorf("PostFinance was asked to save a refused address: %d records", pf.records())
	}
}

// Once PostFinance has the address, the audit log says so, whatever comes
// after.
func TestAnAddressChangeIsAudited(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	setAddress(t, s, `{"billing_address":`+acmeAddress+`}`)
	setAddress(t, s, `{"billing_address":null}`)
	rows, err := st.Pool().Query(ctx, `SELECT detail->>'billing_address' FROM audit_log
		WHERE action = 'billing.account.update' AND org_id = 'org_1' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if strings.Join(got, ",") != "set,removed" {
		t.Errorf("audit entries = %q", got)
	}
}

func TestAnOrganisationIsCreatedWithItsBillingAddress(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	w := invoke(s.createOrg, operator(), http.MethodPost, "/v1/orgs",
		`{"name":"Acme","billing_address":`+acmeAddress+`}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("createOrg = %d %s", w.Code, w.Body)
	}
	var org store.Org
	_ = json.Unmarshal(w.Body.Bytes(), &org)
	if rec := pf.record(org.ID); rec == nil || rec.addresses[rec.byDefault] != acmeForPostFinance {
		t.Errorf("PostFinance holds %+v", rec)
	}
	if keptAnywhere(t, st) {
		t.Error("Keera's database holds the address")
	}

	// A name that is taken creates nothing, at PostFinance either.
	before := pf.records()
	w = invoke(s.createOrg, operator(), http.MethodPost, "/v1/orgs",
		`{"name":"Acme","billing_address":`+acmeAddress+`}`)
	if w.Code != http.StatusConflict || pf.records() != before {
		t.Errorf("createOrg = %d, %d records, want %d", w.Code, pf.records(), before)
	}
}

// With PostFinance away, an organisation with an address is not created, so
// it never lacks the address it was given.
func TestAnOrganisationIsNotCreatedWithoutPostFinance(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)
	pf.setDown(true)

	w := invoke(s.createOrg, operator(), http.MethodPost, "/v1/orgs",
		`{"name":"Acme","billing_address":`+acmeAddress+`}`)
	if w.Code != http.StatusBadGateway {
		t.Errorf("createOrg = %d %s", w.Code, w.Body)
	}
	orgs, _ := st.ListOrgs(ctx)
	if len(orgs) != 1 {
		t.Errorf("%d organisations, want only org_1", len(orgs))
	}
	// Without an address, PostFinance is not asked.
	if w := invoke(s.createOrg, operator(), http.MethodPost, "/v1/orgs", `{"name":"Acme"}`); w.Code != http.StatusCreated {
		t.Errorf("createOrg without an address = %d %s", w.Code, w.Body)
	}
}

func TestABillingAddressIsChecked(t *testing.T) {
	for _, c := range []struct{ name, body string }{
		{"no street", `{"name":"Acme AG","postcode":"8001","city":"Zürich","country":"CH"}`},
		{"a country name", `{"name":"Acme AG","street":"Bahnhofstrasse 1","postcode":"8001",
			"city":"Zürich","country":"Switzerland"}`},
		{"a line too long", `{"name":"` + strings.Repeat("a", 101) + `"}`},
		{"a postcode PostFinance would refuse", `{"name":"Acme AG","street":"Bahnhofstrasse 1",
			"postcode":"` + strings.Repeat("8", 41) + `","city":"Zürich","country":"CH"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var a store.Address
			if err := json.Unmarshal([]byte(c.body), &a); err != nil {
				t.Fatal(err)
			}
			if cleanAddress(&a) == "" {
				t.Errorf("%s passed", c.body)
			}
		})
	}
	var a store.Address
	_ = json.Unmarshal([]byte(acmeAddress), &a)
	if msg := cleanAddress(&a); msg != "" || a.Name != "Acme AG" || a.Country != "CH" {
		t.Errorf("a good address: %q, %+v", msg, a)
	}
}

// Without payments there are no receipts, so an address is refused rather
// than kept for nothing.
func TestWithoutPaymentsAnAddressIsRefused(t *testing.T) {
	s := &Server{}
	w := invoke(s.createOrg, operator(), http.MethodPost, "/v1/orgs",
		`{"name":"Acme","billing_address":`+acmeAddress+`}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("createOrg = %d %s", w.Code, w.Body)
	}
}

// Creating an organisation without an address says nothing of one in the
// audit log, and with one says only that it was set.
func TestAnOrganisationsAuditEntrySaysOnlyWhetherItHasAnAddress(t *testing.T) {
	st, ctx := routerStore(t)
	pf := newFakePostFinance(t)
	s, _ := paymentServer(ctx, t, st, pf)

	for _, body := range []string{`{"name":"Plain"}`, `{"name":"Acme","billing_address":` + acmeAddress + `}`} {
		if w := invoke(s.createOrg, operator(), http.MethodPost, "/v1/orgs", body); w.Code != http.StatusCreated {
			t.Fatalf("createOrg = %d %s", w.Code, w.Body)
		}
	}
	rows, err := st.Pool().Query(ctx, `SELECT detail->>'name', detail ? 'billing_address',
		coalesce(detail->>'billing_address', '') FROM audit_log WHERE action = 'org.create' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var name, value string
		var has bool
		if err := rows.Scan(&name, &has, &value); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s:%t:%s", name, has, value))
	}
	if strings.Join(got, ",") != "Plain:false:,Acme:true:set" {
		t.Errorf("audit entries = %q", got)
	}
}
