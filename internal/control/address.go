package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/payment"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// The longest lines of a billing address: what PostFinance takes, and no
// more than 100.
const (
	maxAddressField = 100
	maxPostcode     = 40
)

// cleanAddress trims an address and says what is wrong with it, or nothing.
func cleanAddress(a *store.Address) string {
	for _, f := range []*string{&a.Name, &a.Street, &a.Postcode, &a.City, &a.Country, &a.VATNumber} {
		*f = strings.TrimSpace(*f)
		if utf8.RuneCountInString(*f) > maxAddressField {
			return "each line of 'billing_address' is up to 100 characters"
		}
	}
	if utf8.RuneCountInString(a.Postcode) > maxPostcode {
		return "'billing_address.postcode' is up to 40 characters"
	}
	a.Country = strings.ToUpper(a.Country)
	switch {
	case a.Name == "" || a.Street == "" || a.Postcode == "" || a.City == "" || a.Country == "":
		return "'billing_address' needs 'name', 'street', 'postcode', 'city' and 'country'; " +
			"'vat_number' is optional"
	case !isCountryCode(a.Country):
		return "'billing_address.country' is a two-letter country code, such as CH"
	}
	return ""
}

func isCountryCode(s string) bool {
	return len(s) == 2 && 'A' <= s[0] && s[0] <= 'Z' && 'A' <= s[1] && s[1] <= 'Z'
}

// newAddress checks an address given to create an organisation. Nil is no
// address. A deployment without payments has no receipts to put it on.
func (s *Server) newAddress(w http.ResponseWriter, a *store.Address) bool {
	if a == nil {
		return true
	}
	if s.opts.Payments == nil {
		badRequest(w, "this deployment takes no payments, so it has no use for a 'billing_address'")
		return false
	}
	if msg := cleanAddress(a); msg != "" {
		badRequest(w, msg)
		return false
	}
	return true
}

// addressTimeout bounds the calls to PostFinance that someone waits on.
const addressTimeout = 10 * time.Second

func toPostFinance(a *store.Address) *payment.Address {
	if a == nil {
		return nil
	}
	return &payment.Address{
		OrganizationName: a.Name, Street: a.Street, Postcode: a.Postcode, City: a.City,
		Country: a.Country, SalesTaxNumber: a.VATNumber,
	}
}

func fromPostFinance(a *payment.Address) *store.Address {
	if a == nil {
		return nil
	}
	return &store.Address{
		Name: a.OrganizationName, Street: a.Street, Postcode: a.Postcode, City: a.City,
		Country: a.Country, VATNumber: a.SalesTaxNumber,
	}
}

// addressUnavailable answers that PostFinance did not take part, so nothing
// was changed.
func addressUnavailable(w http.ResponseWriter) {
	httpx.WriteError(w, http.StatusBadGateway, "server_error", "billing_address_unavailable",
		"PostFinance Checkout could not save the billing address, so nothing was changed. "+
			"Try again in a moment")
}

// readAddress fills in an account's billing address from PostFinance, or
// says why it could not.
func (s *Server) readAddress(ctx context.Context, a *store.CreditAccount) {
	ctx, cancel := context.WithTimeout(ctx, addressTimeout)
	defer cancel()
	addr, err := s.postFinanceAddress(ctx, a.OrgID)
	if err != nil {
		s.log.Warn("reading a billing address from PostFinance failed", "org_id", a.OrgID,
			"error", err)
		a.AddressError = "PostFinance Checkout could not be asked for the billing address; " +
			"try again in a moment"
		return
	}
	a.BillingAddress = fromPostFinance(addr)
}

// updateAddress changes an organisation's billing address, raw being the
// address or null to remove it. PostFinance saves it before the answer, and
// the audit log records it as soon as PostFinance has.
func (s *Server) updateAddress(w http.ResponseWriter, r *http.Request, p *authn.Principal,
	orgID string, raw json.RawMessage,
) {
	var address *store.Address
	if string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		address = new(store.Address)
		if err := dec.Decode(address); err != nil {
			badRequest(w, "'billing_address' is an object with 'name', 'street', 'postcode', "+
				"'city', 'country' and 'vat_number', or null to remove it")
			return
		}
		if msg := cleanAddress(address); msg != "" {
			badRequest(w, msg)
			return
		}
	}
	orgName, err := s.st.ScopeName(r.Context(), policy.ScopeOrg, orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Read before the change, so nothing can fail after it.
	a, err := s.st.CreditAccount(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.saveAddress(r.Context(), orgID, orgName, address); err != nil {
		s.log.Error("saving a billing address at PostFinance failed", "org_id", orgID,
			"error", err)
		addressUnavailable(w)
		return
	}
	s.auditf(r, p, orgID, "billing.account.update", "org", orgID,
		map[string]any{"billing_address": addressChange(address)})
	a.BillingAddress = address
	httpx.WriteJSON(w, http.StatusOK, a)
}

// postFinanceAddress is an organisation's billing address, nil for none.
func (s *Server) postFinanceAddress(ctx context.Context, orgID string) (*payment.Address, error) {
	c := s.opts.Payments.Client
	customer, err := c.FindCustomer(ctx, orgID)
	if err != nil || customer == 0 {
		return nil, err
	}
	return c.BillingAddress(ctx, customer)
}

// saveAddress makes a the billing address of an organisation's customer
// record at PostFinance. The record is the one payments made under the
// organisation's id, or a new one with that id. Nil removes the address.
func (s *Server) saveAddress(ctx context.Context, orgID, orgName string, a *store.Address) error {
	ctx, cancel := context.WithTimeout(ctx, addressTimeout)
	defer cancel()
	c := s.opts.Payments.Client
	customer, err := c.FindCustomer(ctx, orgID)
	switch {
	case err != nil:
		return err
	case customer != 0:
		return c.SetBillingAddress(ctx, customer, toPostFinance(a))
	case a == nil:
		return nil
	}
	_, err = s.createCustomer(ctx, orgID, orgName, a)
	return err
}

// createCustomer creates a customer record with a as its billing address.
// A record left half made is removed again.
func (s *Server) createCustomer(ctx context.Context, orgID, orgName string,
	a *store.Address,
) (int64, error) {
	c := s.opts.Payments.Client
	customer, err := c.CreateCustomer(ctx, payment.NewCustomer{
		CustomerID: orgID,
		MetaData:   map[string]string{"org_id": orgID, "org_name": orgName},
	})
	if err != nil {
		return 0, err
	}
	if err := c.SetBillingAddress(ctx, customer, toPostFinance(a)); err != nil {
		s.dropCustomer(ctx, customer)
		return 0, err
	}
	return customer, nil
}

// newOrgCustomer makes the customer record of an organisation about to be
// created, so the organisation is only created if PostFinance has its
// address. A new organisation has no record to find. Zero for no address.
func (s *Server) newOrgCustomer(ctx context.Context, orgID, orgName string,
	a *store.Address,
) (int64, error) {
	if a == nil {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, addressTimeout)
	defer cancel()
	return s.createCustomer(ctx, orgID, orgName, a)
}

// dropCustomer removes a customer record whose organisation was not
// created. If that fails, the record stays in PostFinance's back office.
func (s *Server) dropCustomer(ctx context.Context, customer int64) {
	if customer == 0 {
		return
	}
	if err := s.opts.Payments.Client.DeleteCustomer(context.WithoutCancel(ctx), customer); err != nil {
		s.log.Warn("removing an unused customer record at PostFinance failed",
			"customer", customer, "error", err)
	}
}

// addressChange is how the audit log records an address change. The address
// itself stays at PostFinance.
func addressChange(a *store.Address) string {
	if a == nil {
		return "removed"
	}
	return "set"
}

// addressGiven is how the audit log records the address a new organisation
// was given: "set", or nothing for none.
func addressGiven(a *store.Address) string {
	if a == nil {
		return ""
	}
	return "set"
}
