package control

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/id"
	"github.com/bespinian/keera-gateway/internal/payment"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/store"
)

// Payments is how organisations pay for the deployment's provider keys in
// advance, by card through PostFinance Checkout. See https://docs.keera.ch/manage/billing/.
type Payments struct {
	Client *payment.Client
	// VATBP is the VAT added to every payment, in basis points.
	VATBP int64
}

// recentPayments is how many payments the account shows.
const recentPayments = 10

// The bounds of one payment, in CHF micros. The upper catches a typo before a
// card does.
const (
	minTopUp = 1_000_000
	maxTopUp = 10_000_000_000
)

// The fee on every card payment: CHF 0.18 plus 1.55% of the credit, the
// percentage at least CHF 0.20. It is paid on top and not credited.
const (
	feeFixed   = 180_000
	feeBP      = 155
	feeMinPart = 200_000
)

// payments answers for a route that needs payments, and says so on a
// deployment without them.
func (s *Server) payments(w http.ResponseWriter) *Payments {
	if s.opts.Payments == nil {
		switchedOff(w, "payments_disabled",
			"this deployment takes no payments: nobody pays in advance. See https://docs.keera.ch/manage/billing/")
	}
	return s.opts.Payments
}

// creditAccount is an organisation's credit, its settings and its latest
// payments, as the panel shows them.
func (s *Server) creditAccount(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	orgID, ok := s.queryOrg(w, r, p)
	if !ok {
		return
	}
	pay := s.opts.Payments
	if pay == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"payments": false})
		return
	}
	// Someone back from the payment page sees the payment now, not when the
	// webhook arrives. After a few seconds the page shows it as pending.
	settleCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	s.settleRecent(settleCtx, orgID)
	cancel()
	a, err := s.st.CreditAccount(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.readAddress(r.Context(), &a)
	// The panel shows these and pages back through listPayments for older ones.
	list, err := s.st.ListPayments(r.Context(), orgID, "", recentPayments)
	if err != nil {
		s.fail(w, err)
		return
	}
	charges, err := s.st.ListCharges(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"payments":         true,
		"vat_bp":           pay.VATBP,
		"fee_fixed_micros": feeFixed,
		"fee_bp":           feeBP,
		"fee_min_micros":   feeMinPart,
		"topup_min_micros": minTopUp,
		"topup_max_micros": maxTopUp,
		"account":          a,
		"recent":           list,
		"charges":          charges,
	})
}

// settleRecent looks up the pending payments an organisation started in the
// last hour, at most a few.
func (s *Server) settleRecent(ctx context.Context, orgID string) {
	list, err := s.st.PendingPaymentsOf(ctx, orgID, time.Now().Add(-time.Hour), 5)
	if err != nil {
		return
	}
	for _, pay := range list {
		if pay.TransactionID != 0 {
			if err := s.settle(ctx, pay); err != nil {
				s.log.Warn("reading a payment from PostFinance failed", "payment", pay.ID, "error", err)
			}
		}
	}
}

// updateCreditAccount sets the automatic top-up and the billing address, and
// for operators whether the organisation is billed by invoice.
func (s *Server) updateCreditAccount(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if s.payments(w) == nil {
		return
	}
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	var in struct {
		TopUpBelowMicros *int64 `json:"topup_below_micros"`
		TopUpMicros      *int64 `json:"topup_micros"`
		Invoiced         *bool  `json:"invoiced"`
		// Null removes the address; left out, it stays.
		BillingAddress json.RawMessage `json:"billing_address"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.BillingAddress) > 0 {
		// The address goes to PostFinance, outside Keera's database, so it
		// comes alone: a second write that failed after it could not take
		// it back.
		if in.TopUpBelowMicros != nil || in.TopUpMicros != nil || in.Invoiced != nil {
			badRequest(w, "send 'billing_address' on its own, without the other settings")
			return
		}
		s.updateAddress(w, r, p, orgID, in.BillingAddress)
		return
	}
	if in.Invoiced != nil && !p.Unrestricted() {
		forbid(w, "only an operator can bill an organisation by invoice")
		return
	}
	if _, err := s.st.ScopeName(r.Context(), policy.ScopeOrg, orgID); err != nil {
		s.fail(w, err)
		return
	}
	if (in.TopUpBelowMicros == nil) != (in.TopUpMicros == nil) {
		badRequest(w, "set 'topup_below_micros' and 'topup_micros' together; both 0 turns "+
			"the automatic top-up off")
		return
	}
	if in.TopUpMicros != nil {
		below, amount := *in.TopUpBelowMicros, *in.TopUpMicros
		switch {
		case below == 0 && amount == 0:
		case below <= 0 || below > maxTopUp:
			badRequest(w, "'topup_below_micros' is the balance that starts a top-up; give one "+
				"above "+policy.FormatPrice(0)+" and up to "+policy.FormatPrice(maxTopUp))
			return
		default:
			if msg := checkAmount(amount); msg != "" {
				badRequest(w, "'topup_micros': "+msg)
				return
			}
			// Otherwise one top-up would not lift the balance over the
			// threshold, and the next would follow ten minutes later.
			if amount < below {
				badRequest(w, "'topup_micros' must be at least 'topup_below_micros', so one "+
					"top-up lifts the credit above the threshold")
				return
			}
		}
	}
	a, err := s.st.UpdateCredit(r.Context(), orgID, store.CreditSettings{
		TopUpBelowMicros: in.TopUpBelowMicros, TopUpMicros: in.TopUpMicros, Invoiced: in.Invoiced,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, orgID, "billing.account.update", "org", orgID, map[string]any{
		"topup_below_micros": in.TopUpBelowMicros, "topup_micros": in.TopUpMicros,
		"invoiced": in.Invoiced,
	})
	if in.Invoiced != nil {
		s.refreshCredit(r.Context())
	}
	httpx.WriteJSON(w, http.StatusOK, a)
}

// checkAmount says what is wrong with an amount to pay, or nothing.
func checkAmount(micros int64) string {
	switch {
	case micros < minTopUp || micros > maxTopUp:
		return "pay from " + policy.FormatPrice(minTopUp) + " to " +
			policy.FormatPrice(maxTopUp)
	case micros%10_000 != 0:
		return "give whole centimes"
	}
	return ""
}

// forgetCard removes the saved card, here and at PostFinance. The automatic
// top-up stops with it. An organisation with recurring charges keeps its card:
// paying with another one replaces it.
func (s *Server) forgetCard(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	pay := s.payments(w)
	if pay == nil {
		return
	}
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	charges, err := s.st.ListCharges(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(charges) > 0 {
		conflict(w, "card_required", "this organisation has recurring charges, which are "+
			"charged to the saved card, so it cannot be forgotten. Paying with another card "+
			"and saving it replaces it. See https://docs.keera.ch/manage/billing/#recurring-charges")
		return
	}
	token, err := s.st.ForgetCard(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if token != 0 {
		s.deleteToken(r.Context(), pay, token)
	}
	s.auditf(r, p, orgID, "billing.card.remove", "org", orgID, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"org_id": orgID, "deleted": true})
}

// deleteToken asks PostFinance to forget a card. Keera has already: if this
// fails, the token is never charged again, and stays in the back office.
func (s *Server) deleteToken(ctx context.Context, pay *Payments, token int64) {
	if err := pay.Client.DeleteToken(ctx, token); err != nil {
		s.log.Warn("PostFinance did not forget a saved card", "token", token, "error", err)
	}
}

// createTopUp starts a payment, and answers the payment page to send the
// person to. The credit is added once PostFinance says it is paid.
func (s *Server) createTopUp(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	pay := s.payments(w)
	if pay == nil {
		return
	}
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	var in struct {
		AmountMicros int64 `json:"amount_micros"`
		SaveCard     bool  `json:"save_card"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if msg := checkAmount(in.AmountMicros); msg != "" {
		badRequest(w, "'amount_micros': "+msg)
		return
	}
	pm := pay.newPayment(orgID, store.PaymentTopUp, in.AmountMicros, p.Actor())
	pm.SaveCard = in.SaveCard
	s.payOnPage(w, r, p, pm, "billing.topup")
}

// payOnPage starts a payment the person makes on the payment page, and
// answers that page's address.
func (s *Server) payOnPage(w http.ResponseWriter, r *http.Request, p *authn.Principal,
	pm store.Payment, action string,
) {
	pay := s.opts.Payments
	switch err := s.st.CreatePayment(r.Context(), pm); {
	case errors.Is(err, store.ErrTopUpUnderway):
		conflict(w, "charge_underway", "the saved card is being charged for this period; "+
			"check again in a few minutes")
		return
	case err != nil:
		s.fail(w, err)
		return
	}
	t := transactionFor(pm, p.Email, pay.VATBP)
	t.BillingAddress = s.billingAddress(r.Context(), pm.OrgID)
	back := s.opts.PublicURL + "/billing?payment=" + pm.ID
	t.SuccessURL, t.FailedURL = back, back
	if pm.SaveCard {
		t.TokenizationMode = payment.SaveCard
	}
	tx, err := s.startTransaction(r.Context(), &pm, t)
	var page string
	if err == nil {
		page, err = pay.Client.PaymentPageURL(r.Context(), tx.ID)
	}
	if err != nil {
		s.log.Error("starting a payment failed", "payment", pm.ID, "error", err)
		s.settleFailed(r.Context(), pm, "PostFinance Checkout could not start the payment", false)
		httpx.WriteError(w, http.StatusBadGateway, "server_error", "payment_unavailable",
			"PostFinance Checkout could not start the payment; nothing was charged. Try again in a moment")
		return
	}
	s.auditf(r, p, pm.OrgID, action, "payment", pm.ID, map[string]any{
		"micros": pm.AmountMicros, "fee_micros": pm.FeeMicros, "save_card": pm.SaveCard,
		"charge_id": pm.ChargeID,
	})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"payment": pm, "url": page})
}

// newPayment is a pending payment of micros, with its VAT and fee.
func (pay *Payments) newPayment(orgID string, kind store.PaymentKind, micros int64,
	actor string,
) store.Payment {
	return store.Payment{
		ID: id.New("pay"), OrgID: orgID, Kind: kind, AmountMicros: micros,
		VATMicros: vatOn(micros, pay.VATBP), FeeMicros: feeOn(micros),
		Actor: actor, State: store.PaymentPending,
	}
}

// startTransaction creates the PostFinance transaction t for pm, and ties
// the two together.
func (s *Server) startTransaction(ctx context.Context, pm *store.Payment,
	t payment.NewTransaction,
) (payment.Transaction, error) {
	tx, err := s.opts.Payments.Client.Create(ctx, t)
	if err != nil {
		return tx, err
	}
	pm.TransactionID = tx.ID
	return tx, s.st.SetTransaction(ctx, pm.ID, tx.ID)
}

// billingAddress is what an organisation's receipt is made out to, read from
// its customer record at PostFinance, nil for none. A payment goes ahead
// without it: its receipt then has no address.
func (s *Server) billingAddress(ctx context.Context, orgID string) *payment.Address {
	ctx, cancel := context.WithTimeout(ctx, addressTimeout)
	defer cancel()
	a, err := s.postFinanceAddress(ctx, orgID)
	if err != nil {
		s.log.Warn("reading a billing address from PostFinance failed; the payment has none",
			"org_id", orgID, "error", err)
	}
	return a
}

// vatOn is the VAT on an amount, to the centime.
func vatOn(micros, bp int64) int64 {
	return int64(math.Round(float64(micros)*float64(bp)/10_000/10_000)) * 10_000
}

// feeOn is the transaction fee on an amount, to the centime.
func feeOn(micros int64) int64 {
	part := max(micros*feeBP/10_000, feeMinPart)
	return feeFixed + (part+5_000)/10_000*10_000
}

// transactionFor is the PostFinance transaction that pays for a payment.
func transactionFor(pm store.Payment, email string, vatBP int64) payment.NewTransaction {
	item := payment.LineItem{
		Name: "Keera credit", Quantity: 1, Type: "PRODUCT",
		AmountIncludingTax: payment.Amount(pm.AmountMicros + pm.VATMicros),
		UniqueID:           "credit", SKU: "keera-credit",
	}
	if pm.Kind == store.PaymentCharge {
		item.Name, item.UniqueID, item.SKU = lineItemName(pm), "charge", "keera-charge"
	}
	if vatBP > 0 {
		item.Taxes = []payment.Tax{{Rate: payment.Percent(vatBP), Title: "VAT"}}
	}
	items := []payment.LineItem{item}
	// A payment started before the fee has none.
	if pm.FeeMicros > 0 {
		items = append(items, payment.LineItem{
			Name: "Transaction fee", Quantity: 1, Type: "FEE",
			AmountIncludingTax: payment.Amount(pm.FeeMicros), UniqueID: "fee",
		})
	}
	return payment.NewTransaction{
		Currency: policy.Currency, LineItems: items,
		CustomerID: pm.OrgID, CustomerEmailAddress: email, MerchantReference: pm.ID,
		CompletionBehavior: "COMPLETE_IMMEDIATELY",
		MetaData:           map[string]string{"org_id": pm.OrgID, "payment_id": pm.ID},
	}
}

// listPayments lists payments, newest first: an organisation's, or for an
// operator every one's.
func (s *Server) listPayments(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	q := r.URL.Query()
	orgID, ok := s.scopeOrg(w, p, q.Get("org_id"))
	if !ok {
		return
	}
	limit, ok := pageLimit(w, q)
	if !ok {
		return
	}
	// A payment's id is text, not a number like a request's, so it is read
	// here rather than by page.
	list, err := s.st.ListPayments(r.Context(), orgID, q.Get("before"), limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := map[string]any{"data": list}
	if len(list) > 0 {
		out["next_before"] = list[len(list)-1].ID
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// paymentReceipt is the PDF invoice PostFinance renders for a paid payment. It
// is read each time, so a change to the invoice template shows in every
// receipt. A grant has none: nobody paid for it.
func (s *Server) paymentReceipt(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	pay := s.payments(w)
	if pay == nil || !s.requireAdmin(w, p) {
		return
	}
	pm, err := s.st.Payment(r.Context(), r.PathValue("id"))
	if err == nil && !p.CanAdminOrg(pm.OrgID) {
		// 404, not 403, so payment ids cannot be probed.
		err = store.ErrNotFound
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if pm.Kind == store.PaymentGrant {
		conflict(w, "no_receipt", "a grant has no receipt: nobody paid for it")
		return
	}
	if pm.State != store.PaymentPaid || pm.TransactionID == 0 {
		conflict(w, "no_receipt", "only a paid payment has a receipt; this one is "+
			string(pm.State))
		return
	}
	pdf, err := pay.Client.InvoiceDocument(r.Context(), pm.TransactionID)
	if err != nil {
		s.log.Warn("reading a receipt from PostFinance failed", "payment", pm.ID,
			"transaction", pm.TransactionID, "error", err)
		httpx.WriteError(w, http.StatusBadGateway, "server_error", "receipt_unavailable",
			"PostFinance Checkout did not hand out the receipt; try again in a moment")
		return
	}
	name := "keera-receipt-" + pm.CreatedAt.UTC().Format("2006-01-02") + "-" + pm.ID + ".pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(pdf)))
	_, _ = w.Write(pdf)
}

// grantCredit adds credit to an organisation without a payment, or takes
// some away: a trial, a refund, money that came by bank transfer.
func (s *Server) grantCredit(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if s.payments(w) == nil {
		return
	}
	if !operatorOnly(w, p, "grant credit") {
		return
	}
	var in struct {
		OrgID        string `json:"org_id"`
		AmountMicros int64  `json:"amount_micros"`
		Note         string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	switch {
	case in.OrgID == "":
		needOrg(w, "send the 'org_id' of the organisation to credit")
		return
	case in.AmountMicros == 0 || in.AmountMicros < -maxTopUp || in.AmountMicros > maxTopUp:
		badRequest(w, "'amount_micros' is the credit to add, or below 0 to take away, up to "+
			policy.FormatPrice(maxTopUp))
		return
	case in.Note == "":
		badRequest(w, "a 'note' is required: it says why, in the organisation's payments")
		return
	}
	if _, err := s.st.ScopeName(r.Context(), policy.ScopeOrg, in.OrgID); err != nil {
		s.fail(w, err)
		return
	}
	g, err := s.st.Grant(r.Context(), store.Payment{
		ID: id.New("pay"), OrgID: in.OrgID, AmountMicros: in.AmountMicros, Actor: p.Actor(), Note: in.Note,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, in.OrgID, "billing.grant", "payment", g.ID, in)
	s.refreshCredit(r.Context())
	httpx.WriteJSON(w, http.StatusCreated, g)
}

// postFinanceWebhook handles PostFinance saying a transaction changed. The call
// is not trusted: it only names a transaction, which is read back over the
// authenticated API. Only a pending or failed Keera payment is read, since a
// failed one can still be paid late.
func (s *Server) postFinanceWebhook(w http.ResponseWriter, r *http.Request) {
	pay := s.opts.Payments
	if pay == nil {
		http.NotFound(w, r)
		return
	}
	var in struct {
		EntityID int64  `json:"entityId"`
		Entity   string `json:"listenerEntityTechnicalName"`
		SpaceID  int64  `json:"spaceId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		badRequest(w, "this is not a PostFinance Checkout webhook")
		return
	}
	// Anything else is acknowledged, so PostFinance does not keep sending it.
	if in.Entity != "Transaction" || in.SpaceID != pay.Client.SpaceID() {
		w.WriteHeader(http.StatusOK)
		return
	}
	pm, err := s.st.PaymentByTransaction(r.Context(), in.EntityID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && pm.State == store.PaymentPaid) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err == nil {
		err = s.settle(r.Context(), pm)
	}
	if err != nil {
		// PostFinance tries again later.
		s.log.Warn("a PostFinance webhook could not be handled", "transaction", in.EntityID, "error", err)
		httpx.WriteError(w, http.StatusServiceUnavailable, "server_error", "", "try again later")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// settle reads a payment's transaction, and ends the payment if the transaction
// has ended. A failed payment is read too, since it can still be paid.
func (s *Server) settle(ctx context.Context, pm store.Payment) error {
	if pm.State == store.PaymentPaid || pm.TransactionID == 0 {
		return nil
	}
	tx, err := s.opts.Payments.Client.Get(ctx, pm.TransactionID)
	if err != nil {
		return err
	}
	return s.settleWith(ctx, pm, tx)
}

// settleWith ends a payment as its transaction says. A transaction still
// under way leaves it pending.
func (s *Server) settleWith(ctx context.Context, pm store.Payment, tx payment.Transaction) error {
	pay := s.opts.Payments
	var how store.Settlement
	switch {
	case tx.Paid() && !paidInFull(pm, tx):
		// Keera made the transaction, so this should never happen; if it
		// does, an operator has to look before any credit is added.
		s.log.Error("a payment's transaction is for another amount; no credit was added",
			"payment", pm.ID, "transaction", tx.ID, "currency", tx.Currency,
			"amount", tx.AuthorizationAmount)
		how.Note = "the amount paid does not match; ask the operator of this deployment"
	case tx.Paid():
		how.Paid = true
		if pm.SaveCard && tx.TokenID() == 0 {
			// Paid with a method PostFinance cannot charge again by itself.
			how.Note = "paid, but this payment method cannot be saved to be charged again"
		}
		if pm.SaveCard && tx.TokenID() != 0 {
			card, err := pay.Client.Card(ctx, tx.TokenID())
			if err != nil {
				s.log.Warn("reading a saved card failed", "token", tx.TokenID(), "error", err)
			}
			how.Token = tx.TokenID()
			how.Card = &store.SavedCard{Label: cmp.Or(card.Label, "Saved card")}
			if !card.Expires.IsZero() {
				how.Card.ExpiresAt = &card.Expires
			}
		}
	case tx.Failed():
		how.Note = cmp.Or(tx.UserFailureMessage, "the payment did not go through")
	default:
		return nil
	}
	done, err := s.st.Settle(ctx, pm.ID, how)
	if err != nil || !done.Ended {
		return err
	}
	settled := done.Payment
	if done.Twice {
		s.log.Error("a recurring charge was paid twice for the same period; refund one in "+
			"PostFinance Checkout", "payment", settled.ID, "charge", settled.ChargeID,
			"transaction", settled.TransactionID)
	}
	if done.OldToken != 0 {
		s.deleteToken(ctx, pay, done.OldToken)
	}
	s.refreshCredit(ctx)
	if done.Lifted {
		// Lifting a signed-up organisation's limit changes what its models
		// may reach. Any other payment changes only the balance.
		s.announce(ctx, registry.OrgChange(settled.OrgID))
	}
	s.auditPayment(ctx, settled)
	return nil
}

// auditPayment records how a payment ended, however it was settled.
func (s *Server) auditPayment(ctx context.Context, settled store.Payment) {
	if err := s.st.Audit(ctx, "payments", settled.OrgID, "billing.payment."+string(settled.State),
		"payment", settled.ID, map[string]any{"micros": settled.AmountMicros, "note": settled.Note}); err != nil {
		s.log.Warn("writing audit entry failed", "error", err, "action", "billing.payment")
	}
}

// paidInFull reports whether a transaction is for what the payment asked.
func paidInFull(pm store.Payment, tx payment.Transaction) bool {
	cents := int64(math.Round(tx.AuthorizationAmount * 100))
	return tx.Currency == policy.Currency && cents == (pm.AmountMicros+pm.VATMicros+pm.FeeMicros)/10_000
}

// refreshCredit lets this replica's gateway see a balance that changed. The
// others see it within KEERA_SPEND_REFRESH.
func (s *Server) refreshCredit(ctx context.Context) {
	if err := s.reg.RefreshCredit(ctx); err != nil {
		s.log.Warn("reading the credit failed", "error", err)
	}
}

// PaymentsEvery is how often the automatic top-ups and the pending payments
// are looked at.
const PaymentsEvery = 30 * time.Second

// CheckPayments charges the saved cards of accounts that ran low and of
// recurring charges that are due, and settles payments whose webhook never
// came. A payment is credited once, whether the webhook or this check gets
// there first.
func (s *Server) CheckPayments(ctx context.Context) {
	s.topUpDue(ctx)
	s.chargesDue(ctx)
	s.settlePending(ctx, time.Now())
}

func (s *Server) topUpDue(ctx context.Context) {
	due, err := s.st.DueTopUps(ctx, 20)
	if err != nil {
		s.warnUnlessDone(ctx, "reading the due top-ups failed", "error", err)
		return
	}
	for _, a := range due {
		s.autoTopUp(ctx, a)
	}
}

// autoTopUp charges an account's saved card its top-up.
func (s *Server) autoTopUp(ctx context.Context, a store.CreditAccount) {
	pm := s.opts.Payments.newPayment(a.OrgID, store.PaymentAuto, a.TopUpMicros, "automatic top-up")
	s.chargeCard(ctx, pm, a.CardToken)
}

// chargeCard charges a saved card, with nobody on the payment page: an
// automatic top-up, or a recurring charge.
func (s *Server) chargeCard(ctx context.Context, pm store.Payment, token int64) {
	pay := s.opts.Payments
	switch err := s.st.CreatePayment(ctx, pm); {
	case errors.Is(err, store.ErrTopUpUnderway):
		return
	case err != nil:
		s.log.Warn("starting a charge of a saved card failed", "org_id", pm.OrgID,
			"kind", pm.Kind, "error", err)
		return
	}
	t := transactionFor(pm, "", pay.VATBP)
	t.BillingAddress = s.billingAddress(ctx, pm.OrgID)
	t.Token, t.CustomersPresence = token, "NOT_PRESENT"
	tx, err := s.startTransaction(ctx, &pm, t)
	if err != nil {
		s.log.Warn("a charge of a saved card could not start; it is tried again",
			"org_id", pm.OrgID, "kind", pm.Kind, "error", err)
		s.settleFailed(ctx, pm, "PostFinance Checkout could not be reached", true)
		return
	}
	s.charge(ctx, pm, tx.ID)
}

// charge asks PostFinance to charge a saved card on a payment's transaction,
// and settles the payment by the answer.
func (s *Server) charge(ctx context.Context, pm store.Payment, txID int64) {
	charged, err := s.opts.Payments.Client.Charge(ctx, txID)
	if refused, ok := errors.AsType[*payment.Error](err); ok && refused.TurnedAway() {
		// Not the card's fault, such as a rate limit or a wrong credential:
		// nothing was charged, and the next round tries again.
		s.log.Warn("PostFinance turned a charge of a saved card away; it is tried again",
			"org_id", pm.OrgID, "kind", pm.Kind, "error", err)
		s.settleFailed(ctx, pm, "PostFinance Checkout turned the charge away", true)
		return
	}
	if refused, ok := errors.AsType[*payment.Error](err); ok && refused.Refused() {
		// PostFinance refused to charge the card at all, so nothing was
		// charged, and trying again would be refused again.
		s.log.Warn("PostFinance refused to charge a saved card", "org_id", pm.OrgID,
			"kind", pm.Kind, "error", err)
		s.settleFailed(ctx, pm, "PostFinance refused to charge the saved card", false)
		return
	}
	if err != nil {
		// The charge may have gone through all the same: the transaction is
		// read again until it ends, and charged again if it never started.
		s.log.Warn("a charge of a saved card has no answer yet", "org_id", pm.OrgID,
			"kind", pm.Kind, "error", err)
		return
	}
	if err := s.settleWith(ctx, pm, charged); err != nil {
		s.log.Warn("settling a charge of a saved card failed", "payment", pm.ID, "error", err)
	}
}

// How long a payment may stay pending. One never tied to a transaction was
// interrupted. A payment on the payment page is looked up for a day; after
// that only its webhook settles it, so one paid late is still credited. A
// charge of a saved card still pending after a day stops, and says so,
// because it blocks the next.
const (
	settleAfter = time.Minute
	unstarted   = 10 * time.Minute
	lookUpFor   = 24 * time.Hour
)

// settlePending reads back the payments still pending: their webhook may
// have been lost.
func (s *Server) settlePending(ctx context.Context, now time.Time) {
	list, err := s.st.PendingPayments(ctx, now.Add(-lookUpFor), now.Add(-settleAfter), 50)
	if err != nil {
		s.warnUnlessDone(ctx, "reading the pending payments failed", "error", err)
		return
	}
	for _, pm := range list {
		age := now.Sub(pm.CreatedAt)
		if pm.TransactionID == 0 {
			if age > unstarted {
				s.settleFailed(ctx, pm, "the payment was interrupted before it started", true)
			}
			continue
		}
		tx, err := s.opts.Payments.Client.Get(ctx, pm.TransactionID)
		if err != nil {
			s.log.Warn("reading a payment from PostFinance failed", "payment", pm.ID, "error", err)
			continue
		}
		if pm.OnSavedCard() && tx.Unprocessed() && age <= lookUpFor {
			// The charge never reached PostFinance, say for a network error
			// or a restart. Waiting would only end it as failed a day later.
			s.charge(ctx, pm, tx.ID)
			continue
		}
		if !tx.Paid() && !tx.Failed() && age > lookUpFor {
			s.log.Error("a charge of a saved card has not ended after a day; no other is tried "+
				"until an administrator acts", "payment", pm.ID, "kind", pm.Kind,
				"transaction", tx.ID, "state", tx.State)
			s.settleFailed(ctx, pm, "it did not end within a day; look up "+
				"transaction "+strconv.FormatInt(tx.ID, 10)+" in PostFinance Checkout", false)
			continue
		}
		if err := s.settleWith(ctx, pm, tx); err != nil {
			s.log.Warn("settling a payment failed", "payment", pm.ID, "error", err)
		}
	}
}

// settleFailed ends a payment as failed. A failed charge of a saved card stops
// the next until someone acts, unless retry says the card was not at fault.
// The balance stays as it was, but a recurring charge the card could not pay
// stops the organisation, so the gateway reads that again. It logs its own
// failure, as no caller can do more about it.
func (s *Server) settleFailed(ctx context.Context, pm store.Payment, note string, retry bool) {
	done, err := s.st.Settle(ctx, pm.ID, store.Settlement{Note: note, Retry: retry})
	if err != nil {
		s.log.Warn("a failed payment could not be saved", "payment", pm.ID, "error", err)
		return
	}
	if done.Ended {
		s.auditPayment(ctx, done.Payment)
		if pm.Kind == store.PaymentCharge {
			s.refreshCredit(ctx)
		}
	}
}
