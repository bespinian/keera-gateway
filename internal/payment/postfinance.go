// Package payment takes payments for prepaid credit through PostFinance
// Checkout. See https://docs.keera.ch/operate/settings/#hosted-providers-and-billing.
//
// Card details never reach the gateway: the customer types them on
// PostFinance's payment page. What comes back is a transaction and, if asked
// for, a token to charge the same card again.
package payment

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DefaultURL is PostFinance Checkout. A test space lives at the same address.
const DefaultURL = "https://checkout.postfinance.ch"

// Settings are the PostFinance Checkout account payments go to.
type Settings struct {
	// URL is DefaultURL, or a stand-in in tests.
	URL     string
	SpaceID int64
	// UserID and AuthKey are an application user of that space. AuthKey is
	// decoded already: PostFinance shows it in base64.
	UserID  string
	AuthKey []byte
}

// Client calls the PostFinance Checkout API, version 2.0.
type Client struct {
	s    Settings
	http *http.Client
}

func New(s Settings) *Client {
	s.URL = cmp.Or(strings.TrimRight(s.URL, "/"), DefaultURL)
	return &Client{s: s, http: &http.Client{Timeout: 30 * time.Second}}
}

// SpaceID is the space the client creates transactions in.
func (c *Client) SpaceID() int64 { return c.s.SpaceID }

// SaveCard keeps the card and offers it on the payment page next time.
const SaveCard = "FORCE_CREATION_WITH_ONE_CLICK_PAYMENT"

// LineItem is what a transaction is for.
type LineItem struct {
	Name               string      `json:"name"`
	Quantity           int         `json:"quantity"`
	AmountIncludingTax json.Number `json:"amountIncludingTax"`
	Type               string      `json:"type"`
	UniqueID           string      `json:"uniqueId"`
	SKU                string      `json:"sku,omitempty"`
	Taxes              []Tax       `json:"taxes,omitempty"`
}

// Tax is one tax on a line item, such as VAT.
type Tax struct {
	Rate  json.Number `json:"rate"`
	Title string      `json:"title"`
}

// NewTransaction is a transaction to create.
type NewTransaction struct {
	Currency  string     `json:"currency"`
	LineItems []LineItem `json:"lineItems"`
	// CustomerID ties the transaction, and the card it saves, to an
	// organisation, so the payment page offers that organisation its card.
	CustomerID           string `json:"customerId"`
	CustomerEmailAddress string `json:"customerEmailAddress,omitempty"`
	// BillingAddress is what the receipt is made out to. PostFinance does not
	// take it from the customer record by itself.
	BillingAddress *Address `json:"billingAddress,omitempty"`
	// MerchantReference is Keera's payment id, to find the transaction from
	// PostFinance's back office.
	MerchantReference string `json:"merchantReference"`
	SuccessURL        string `json:"successUrl,omitempty"`
	FailedURL         string `json:"failedUrl,omitempty"`
	TokenizationMode  string `json:"tokenizationMode,omitempty"`
	// Token charges a saved card. CustomersPresence is then NOT_PRESENT.
	Token              int64             `json:"token,omitempty"`
	CustomersPresence  string            `json:"customersPresence,omitempty"`
	CompletionBehavior string            `json:"completionBehavior"`
	MetaData           map[string]string `json:"metaData,omitempty"`
}

// Address is a postal address, as PostFinance keeps it in a customer record
// and takes it on a transaction.
type Address struct {
	OrganizationName string `json:"organizationName,omitempty"`
	Street           string `json:"street,omitempty"`
	Postcode         string `json:"postcode,omitempty"`
	City             string `json:"city,omitempty"`
	// Country is the ISO 3166 code, such as CH.
	Country        string `json:"country,omitempty"`
	SalesTaxNumber string `json:"salesTaxNumber,omitempty"`
}

// Transaction is what Keera reads back of a transaction.
type Transaction struct {
	ID                  int64   `json:"id"`
	State               string  `json:"state"`
	Currency            string  `json:"currency"`
	AuthorizationAmount float64 `json:"authorizationAmount"`
	UserFailureMessage  string  `json:"userFailureMessage"`
	Token               *struct {
		ID int64 `json:"id"`
	} `json:"token"`
}

// Paid reports whether the money is in. Only FULFILL counts: COMPLETED can
// still be held back by a fraud check.
func (t Transaction) Paid() bool { return t.State == "FULFILL" }

// Failed reports whether the transaction will never be paid.
func (t Transaction) Failed() bool {
	return t.State == "FAILED" || t.State == "DECLINE" || t.State == "VOIDED"
}

// Unprocessed reports whether nobody has started to pay the transaction yet.
// Charging a saved card on it is safe: one transaction is paid at most once.
func (t Transaction) Unprocessed() bool {
	return t.State == "CREATE" || t.State == "PENDING"
}

// TokenID is the saved card the transaction made or used, or zero.
func (t Transaction) TokenID() int64 {
	if t.Token == nil {
		return 0
	}
	return t.Token.ID
}

// Card is how a saved card is shown: never its number.
type Card struct {
	// Label is PostFinance's name for the card, such as brand and last digits.
	Label string
	// Expires is when PostFinance stops charging it. Zero when unknown.
	Expires time.Time
}

func (c *Client) Create(ctx context.Context, t NewTransaction) (Transaction, error) {
	var out Transaction
	err := c.do(ctx, http.MethodPost, "/payment/transactions", t, &out)
	return out, err
}

func (c *Client) Get(ctx context.Context, id int64) (Transaction, error) {
	var out Transaction
	err := c.do(ctx, http.MethodGet, txPath(id), nil, &out)
	return out, err
}

func txPath(id int64) string {
	return "/payment/transactions/" + strconv.FormatInt(id, 10)
}

// PaymentPageURL is where to send the customer to pay a transaction.
func (c *Client) PaymentPageURL(ctx context.Context, id int64) (string, error) {
	var raw []byte
	err := c.do(ctx, http.MethodGet, txPath(id)+"/payment-page-url", nil, &raw)
	if err != nil {
		return "", err
	}
	u := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if !strings.HasPrefix(u, "https://") {
		return "", fmt.Errorf("postfinance: the payment page is not an https address: %q", u)
	}
	return u, nil
}

// Charge processes a transaction on a saved card, without the customer.
func (c *Client) Charge(ctx context.Context, id int64) (Transaction, error) {
	var out Transaction
	err := c.do(ctx, http.MethodPost, txPath(id)+"/process-without-interaction", nil, &out)
	return out, err
}

// Card reads how a saved card is shown.
func (c *Client) Card(ctx context.Context, token int64) (Card, error) {
	var v struct {
		Name      string `json:"name"`
		ExpiresOn string `json:"expiresOn"`
		Brand     *struct {
			Name map[string]string `json:"name"`
		} `json:"paymentMethodBrand"`
	}
	err := c.do(ctx, http.MethodGet,
		"/payment/tokens/"+strconv.FormatInt(token, 10)+"/active-version", nil, &v)
	if err != nil {
		return Card{}, err
	}
	card := Card{Label: v.Name}
	if v.Brand != nil {
		if brand := localized(v.Brand.Name); brand != "" && !strings.Contains(card.Label, brand) {
			card.Label = strings.TrimSpace(brand + " " + card.Label)
		}
	}
	if t, err := time.Parse(time.RFC3339, v.ExpiresOn); err == nil {
		card.Expires = t
	}
	return card, nil
}

// InvoiceDocument renders a transaction's invoice, its receipt, from the
// space's invoice template, and returns the PDF.
func (c *Client) InvoiceDocument(ctx context.Context, id int64) ([]byte, error) {
	var v struct {
		// A []byte reads the base64 PostFinance sends.
		Data []byte `json:"data"`
	}
	err := c.call(ctx, http.MethodGet, txPath(id)+"/invoice-document", nil, &v, maxDocument)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(v.Data, []byte("%PDF-")) {
		return nil, errors.New("postfinance: the invoice document is not a PDF")
	}
	return v.Data, nil
}

// NewCustomer is a customer record to create. CustomerID is the same as a
// transaction's, so PostFinance shows the two together.
type NewCustomer struct {
	CustomerID string            `json:"customerId"`
	MetaData   map[string]string `json:"metaData,omitempty"`
}

// CreateCustomer creates a customer record and returns its id.
func (c *Client) CreateCustomer(ctx context.Context, nc NewCustomer) (int64, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, "/customers", nc, &out)
	return out.ID, err
}

// FindCustomer looks up the customer record with the given CustomerID, the
// oldest if there are several, and returns its id, zero for none.
func (c *Client) FindCustomer(ctx context.Context, customerID string) (int64, error) {
	if strings.ContainsAny(customerID, `"\`) {
		return 0, fmt.Errorf("postfinance: cannot search for the customer id %q", customerID)
	}
	q := url.Values{
		"query": {`customerId:"` + customerID + `"`}, "order": {"id:ASC"}, "limit": {"1"},
	}
	var out struct {
		Data []struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/customers/search?"+q.Encode(), nil, &out); err != nil {
		return 0, err
	}
	if len(out.Data) == 0 {
		return 0, nil
	}
	return out.Data[0].ID, nil
}

// DeleteCustomer removes a customer record and its addresses.
func (c *Client) DeleteCustomer(ctx context.Context, customer int64) error {
	return c.do(ctx, http.MethodDelete, customerPath(customer), nil, nil)
}

func customerPath(customer int64) string {
	return "/customers/" + strconv.FormatInt(customer, 10)
}

// customerAddress is one of a customer's addresses.
type customerAddress struct {
	ID      int64   `json:"id"`
	Type    string  `json:"addressType"`
	Default bool    `json:"defaultAddress"`
	Address Address `json:"address"`
}

// billingAddresses lists a customer's billing addresses. A customer has one
// or two, so one page holds them.
func (c *Client) billingAddresses(ctx context.Context, customer int64) ([]customerAddress, error) {
	var out struct {
		Data []customerAddress `json:"data"`
	}
	err := c.do(ctx, http.MethodGet, customerPath(customer)+"/addresses?limit=100", nil, &out)
	return slices.DeleteFunc(out.Data, func(a customerAddress) bool {
		return a.Type != "BILLING" && a.Type != "BOTH"
	}), err
}

// BillingAddress reads a customer's default billing address, nil for none.
func (c *Client) BillingAddress(ctx context.Context, customer int64) (*Address, error) {
	list, err := c.billingAddresses(ctx, customer)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	i := max(slices.IndexFunc(list, func(a customerAddress) bool { return a.Default }), 0)
	return &list[i].Address, nil
}

// SetBillingAddress makes a the customer's billing address, and removes the
// ones before it. Nil removes them all.
func (c *Client) SetBillingAddress(ctx context.Context, customer int64, a *Address) error {
	old, err := c.billingAddresses(ctx, customer)
	if err != nil {
		return err
	}
	if a != nil {
		in := map[string]any{"customer": customer, "addressType": "BILLING", "address": a}
		var added struct {
			ID int64 `json:"id"`
		}
		path := customerPath(customer) + "/addresses"
		if err := c.do(ctx, http.MethodPost, path, in, &added); err != nil {
			return err
		}
		err := c.do(ctx, http.MethodPost, path+"/"+strconv.FormatInt(added.ID, 10)+"/default", nil, nil)
		if err != nil {
			return err
		}
	}
	for _, o := range old {
		err := c.do(ctx, http.MethodDelete,
			customerPath(customer)+"/addresses/"+strconv.FormatInt(o.ID, 10), nil, nil)
		// The new address is the default already, so one left over is
		// unused; the next change tries again.
		if err != nil && a == nil {
			return err
		}
	}
	return nil
}

// DeleteToken forgets a saved card at PostFinance.
func (c *Client) DeleteToken(ctx context.Context, token int64) error {
	return c.do(ctx, http.MethodDelete, "/payment/tokens/"+strconv.FormatInt(token, 10), nil, nil)
}

// localized picks English from a name in several languages, or any of them.
func localized(names map[string]string) string {
	for _, lang := range []string{"en-US", "en-GB", "de-CH"} {
		if n := names[lang]; n != "" {
			return n
		}
	}
	for _, n := range names {
		return n
	}
	return ""
}

// Error is a refusal from PostFinance.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("postfinance: %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// TurnedAway says PostFinance did not look at the request at all: it
// refused Keera's credentials or asked it to slow down. Nothing was done, and
// the same request may pass later.
func (e *Error) TurnedAway() bool {
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return false
}

// Refused says PostFinance read the request and refused it, so sending it
// again would be refused again. A timeout or a conflict is not: the request
// may have been carried out.
func (e *Error) Refused() bool {
	switch e.Status {
	case http.StatusRequestTimeout, http.StatusConflict:
		return false
	}
	return e.Status/100 == 4 && !e.TurnedAway()
}

// maxResponse bounds what is read of an answer. A transaction is a few
// kilobytes; a document is a base64 PDF with the merchant's logo.
const (
	maxResponse = 1 << 20
	maxDocument = 16 << 20
)

// do sends one request. out is a pointer to decode JSON into, a *[]byte for
// a plain text answer, or nil.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	return c.call(ctx, method, path, in, out, maxResponse)
}

// call is do, reading at most limit bytes of the answer.
func (c *Client) call(ctx context.Context, method, path string, in, out any, limit int64) error {
	path = "/api/v2.0" + path
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.s.URL+path, body)
	if err != nil {
		return err
	}
	token, err := c.jwt(method, path, time.Now())
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Space", strconv.FormatInt(c.s.SpaceID, 10))
	req.Header.Set("Accept", "application/json, text/plain")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("postfinance: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return fmt.Errorf("postfinance: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		var v struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &v)
		return &Error{Status: resp.StatusCode, Code: v.Code, Message: v.Message}
	}
	switch o := out.(type) {
	case nil:
		return nil
	case *[]byte:
		*o = raw
		return nil
	default:
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("postfinance: reading the answer: %w", err)
		}
		return nil
	}
}

// jwt signs one request as PostFinance asks: HS256 over the method and path
// with query, issued now, so a captured token is soon useless and never fits
// another request.
func (c *Client) jwt(method, path string, now time.Time) (string, error) {
	if len(c.s.AuthKey) == 0 {
		return "", errors.New("postfinance: no authentication key")
	}
	header, _ := json.Marshal(map[string]any{"alg": "HS256", "typ": "JWT", "ver": 1})
	payload, _ := json.Marshal(map[string]any{
		"sub":           c.s.UserID,
		"iat":           now.Unix(),
		"requestPath":   path,
		"requestMethod": method,
	})
	enc := base64.RawURLEncoding
	signed := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	mac := hmac.New(sha256.New, c.s.AuthKey)
	mac.Write([]byte(signed))
	return signed + "." + enc.EncodeToString(mac.Sum(nil)), nil
}

// Amount writes micro-francs as a PostFinance amount, such as "108.10".
// Anything below a centime is dropped: Keera only asks for whole centimes.
func Amount(micros int64) json.Number {
	sign := ""
	if micros < 0 {
		sign, micros = "-", -micros
	}
	return json.Number(fmt.Sprintf("%s%d.%02d", sign, micros/1_000_000, micros%1_000_000/10_000))
}

// Percent writes basis points as a rate, such as "8.1".
func Percent(bp int64) json.Number {
	return json.Number(strconv.FormatFloat(float64(bp)/100, 'f', -1, 64))
}
