package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

type billingRun struct {
	*cmdRun
	orgFlag  string
	month    string
	amount   float64
	below    float64
	off      bool
	saveCard bool
	note     string
	limit    int
	before   string
	output   string
	name     string
	every    string
	start    string
	address  store.Address
	remove   bool
}

func billingCmd(ctx context.Context, args []string) error {
	r := &billingRun{cmdRun: newCmdRun("billing", args)}
	// grant, charge and invoiced move another organisation's money, so they
	// name it every time rather than trust the chosen one.
	r.fs.StringVar(&r.orgFlag, "org", "", "organisation, by name or id (required)")
	r.fs.StringVar(&r.month, "month", "", "the month to bill, as YYYY-MM (default: this month)")
	r.fs.Float64Var(&r.amount, "amount", 0, "an amount in CHF, such as 100")
	r.reword("topup", "amount", "an amount in CHF, such as 100 (required)")
	r.reword("grant", "amount", "an amount in CHF, such as 100 (required)")
	r.reword("charge", "amount", "the price of each period in CHF, without VAT, such as 500 (required)")
	r.fs.StringVar(&r.name, "name", "", "what the charge pays for, shown on the payment page and the receipt (required)")
	r.reword("address", "name", "the company, or the person, that pays")
	r.fs.StringVar(&r.address.Street, "street", "", "the street and number")
	r.fs.StringVar(&r.address.Postcode, "postcode", "", "the postcode")
	r.fs.StringVar(&r.address.City, "city", "", "the city")
	r.fs.StringVar(&r.address.Country, "country", "", "the two-letter country code, such as CH")
	r.fs.StringVar(&r.address.VATNumber, "vat-number", "", "the VAT number, if any")
	r.fs.BoolVar(&r.remove, "remove", false, "remove the billing address")
	r.fs.StringVar(&r.every, "every", "", "month or year (required)")
	r.fs.StringVar(&r.start, "start", "", "the day the first period starts, as YYYY-MM-DD (default: today)")
	r.fs.Float64Var(&r.below, "below", 0, "the balance in CHF that starts an automatic top-up")
	r.fs.BoolVar(&r.off, "off", false, "turn the automatic top-up off")
	r.reword("invoiced", "off", "make it pay in advance again")
	r.fs.BoolVar(&r.saveCard, "save-card", false,
		"keep the card for automatic top-ups and the next payment")
	r.fs.StringVar(&r.note, "note", "", "why, shown in the organisation's payments")
	r.reword("grant", "note", "why, shown in the organisation's payments (required)")
	r.fs.IntVar(&r.limit, "limit", reportLimit, limitUsage)
	r.reword("payments", "limit", limitUpTo(paymentsMax))
	r.fs.StringVar(&r.before, "before", "", "print the payments older than this one, by its id")
	r.fs.StringVar(&r.output, "output", "",
		"the file to save it to, or - for stdout (default: keera-receipt-<date>-<payment>.pdf)")
	if done, err := r.parse(); done {
		return err
	}
	switch r.verb {
	case "credit":
		return r.credit(ctx)
	case "topup":
		return r.topUp(ctx)
	case "auto-topup":
		return r.autoTopUp(ctx)
	case "forget-card":
		return r.forgetCard(ctx)
	case "address":
		return r.billingAddress(ctx)
	case "grant":
		return r.grant(ctx)
	case "invoiced":
		return r.invoiced(ctx)
	case "payments":
		return r.payments(ctx)
	case "receipt":
		return r.receipt(ctx)
	case "charges":
		return r.charges(ctx)
	case "charge":
		return r.addCharge(ctx)
	case "end-charge":
		return r.endCharge(ctx)
	case "pay-charge":
		return r.payCharge(ctx)
	default:
		return r.report(ctx)
	}
}

// account is path for the organisation given, or the only one there is.
func (r *billingRun) account(ctx context.Context, path string) (string, error) {
	org, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return "", err
	}
	return inOrg(path, org), nil
}

func (r *billingRun) report(ctx context.Context) error {
	org, err := orgIfGiven(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	path := withQuery("/v1/billing", map[string]string{"org_id": org, "month": r.month})
	return doOut(ctx, r.c, "GET", path, nil, r.asJSON, printBilling)
}

type billingResponse struct {
	Month    string             `json:"month"`
	Payments bool               `json:"payments"`
	Data     []store.BillingRow `json:"data"`
	Total    billingTotal       `json:"total"`
}

type billingTotal struct {
	Calls        int64 `json:"calls"`
	BilledMicros int64 `json:"billed_micros"`
}

func printBilling(w *table, res billingResponse) {
	if len(res.Data) == 0 {
		printNone(w, "billed use in "+res.Month, "")
		return
	}
	head := "ORG\tMODEL\tCALLS\tIN\tCACHED\tWRITTEN\tOUT\tAMOUNT"
	if res.Payments {
		head += "\tFROM CREDIT"
	}
	w.header(head)
	for _, b := range res.Data {
		org := b.OrgName
		if org == "" {
			org = b.OrgID + " (deleted)"
		}
		used := fmt.Sprintf("%d\t%d\t%d\t%d\t%d", b.Calls, b.InputTokens, b.CachedInputTokens,
			b.CacheWriteTokens, b.OutputTokens)
		quantity := policy.FormatQuantity(roundQuantity(b.QuantityMicros)) + " " + b.Unit
		switch {
		case b.Service != "":
			// An item has a quantity, not calls or tokens: it goes where the
			// tokens would.
			used = "\t" + quantity + "\t\t\t"
		case b.Unit != "":
			// A model priced per minute of audio has calls and minutes.
			used = fmt.Sprintf("%d\t%s\t\t\t", b.Calls, quantity)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s", org, billedModel(b), used,
			policy.FormatMoney(b.BilledMicros))
		if res.Payments {
			_, _ = fmt.Fprintf(w, "\t%s", policy.FormatMoney(b.CreditMicros))
		}
		_, _ = fmt.Fprintln(w)
	}
	t := res.Total
	_, _ = fmt.Fprintf(w, "total %s\t\t%d\t\t\t\t\t%s", res.Month, t.Calls, policy.FormatMoney(t.BilledMicros))
	_, _ = fmt.Fprintln(w)
}

// billedModel names a row's model, and says when it is the gateway fee rather
// than a list price. A row another service billed names the service and item.
func billedModel(b store.BillingRow) string {
	if b.Service != "" {
		return serviceName(b.Service) + ": " + b.Item
	}
	name := cmp.Or(b.Provider, "self-hosted") + "/" + b.BackendModel
	if b.GatewayFee {
		name += " (gateway fee)"
	}
	return name
}

// serviceName is how a bill names the service that billed a row.
func serviceName(service string) string {
	if service == store.ServiceAgents {
		return "Keera Agents"
	}
	return service
}

// roundQuantity rounds to two decimals, enough to read on a bill. The CSV
// has the exact amount.
func roundQuantity(micros int64) int64 {
	const cent = 10_000
	return (micros + cent/2) / cent * cent
}

type creditResponse struct {
	Payments bool                    `json:"payments"`
	Account  store.CreditAccount     `json:"account"`
	Recent   []store.Payment         `json:"recent"`
	Charges  []store.RecurringCharge `json:"charges"`
}

// confirmForget asks first because PostFinance forgets the card too, so it
// cannot be put back.
func (r *billingRun) confirmForget(ctx context.Context, orgID string) error {
	res, err := r.creditAccount(ctx, orgID)
	if err != nil {
		return err
	}
	if res.Account.Card == nil {
		return errors.New("there is no saved card to forget")
	}
	if len(res.Charges) > 0 {
		return errors.New("the card pays this organisation's recurring charges, so it cannot " +
			"be forgotten; 'keera billing topup --save-card' replaces it with another")
	}
	lines := []string{"  PostFinance forgets it too, so it cannot be put back"}
	if res.Account.TopUpMicros > 0 {
		lines = append(lines, "  the automatic top-up stops")
	}
	lines = append(lines, "'keera billing topup --save-card' saves a card again.")
	return confirm("Forgetting the card "+res.Account.Card.Label+":", lines,
		`word "forget"`, "forget", "the card was kept")
}

// confirmEnd asks for the charge's name, since ending one cannot be undone.
func (r *billingRun) confirmEnd(ctx context.Context, id string) error {
	// An operator's listing without an organisation holds every charge.
	charges, err := list[store.RecurringCharge](ctx, r.c, "/v1/billing/charges")
	if err != nil {
		return err
	}
	i := slices.IndexFunc(charges, func(c store.RecurringCharge) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("no recurring charge %q (see: keera billing charges)", id)
	}
	c := charges[i]
	return confirm(fmt.Sprintf("Ending %s for %s, %s every %s:", c.Name, c.OrgID,
		policy.FormatMoney(c.AmountMicros), c.Every),
		[]string{"  no further period is charged, and it cannot be started again"},
		"charge's name", c.Name, "the charge goes on")
}

var errNoPayments = errors.New("this deployment takes no payments: nobody pays in advance " +
	"(see https://docs.keera.ch/manage/billing/)")

func (r *billingRun) creditAccount(ctx context.Context, orgID string) (creditResponse, error) {
	var res creditResponse
	if err := r.c.do(ctx, "GET", inOrg("/v1/billing/account", orgID), nil, &res); err != nil {
		return res, err
	}
	if !res.Payments {
		return res, errNoPayments
	}
	return res, nil
}

func (r *billingRun) credit(ctx context.Context) error {
	orgID, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	res, err := r.creditAccount(ctx, orgID)
	if err != nil {
		return err
	}
	return out(r.asJSON, res, func(w *table) { printCredit(w, res) })
}

func printCredit(w *table, res creditResponse) {
	a := res.Account
	show(w, "balance", policy.FormatMoney(a.BalanceMicros))
	if a.Invoiced {
		show(w, "billed", "by invoice: it may use the keys without credit")
	}
	if a.TopUpMicros == 0 {
		show(w, "automatic top-up", "off")
	} else {
		show(w, "automatic top-up", policy.FormatMoney(a.TopUpMicros)+" when below "+policy.FormatMoney(a.TopUpBelowMicros))
	}
	if a.Card != nil {
		card := a.Card.Label
		if a.Card.ExpiresAt != nil {
			card += ", expires " + a.Card.ExpiresAt.Format("01/06")
		}
		show(w, "card", card)
	} else {
		show(w, "card", "none: 'keera billing topup --save-card' saves one")
	}
	if a.TopUpError != "" {
		show(w, "last top-up failed", style.warn(a.TopUpError))
	}
	switch {
	case a.AddressError != "":
		show(w, "billing address", style.warn(a.AddressError))
	case a.BillingAddress != nil:
		show(w, "billing address", strings.Join(addressLines(*a.BillingAddress), ", "))
	default:
		show(w, "billing address", "none: 'keera billing address' adds one")
	}
	if len(res.Charges) > 0 {
		_, _ = fmt.Fprintln(w)
		printCharges(w, res.Charges, a.Card != nil, nil)
	}
	if len(res.Recent) > 0 {
		_, _ = fmt.Fprintln(w)
		printPayments(w, res.Recent, nil)
	}
}

// printPayments adds an organisation column when orgNames is set.
func printPayments(w *table, list []store.Payment, orgNames map[string]string) {
	if len(list) == 0 {
		printNone(w, "payments", "keera billing topup --amount 100")
		return
	}
	head := "ID\tWHEN\tKIND\tAMOUNT\tVAT\tFEE\tSTATE\tBY\tNOTE"
	if orgNames != nil {
		head = "ORG\t" + head
	}
	w.header(head)
	for _, p := range list {
		if orgNames != nil {
			_, _ = fmt.Fprintf(w, "%s\t", labelled(orgNames, p.OrgID))
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, p.CreatedAt.Local().Format(minuteLayout),
			p.Kind, policy.FormatMoney(p.AmountMicros), policy.FormatMoney(p.VATMicros), policy.FormatMoney(p.FeeMicros), p.State, p.Actor, dash(paymentNote(p)))
	}
}

// paymentNote is what a charge paid for, and why a payment failed or a grant
// was made.
func paymentNote(p store.Payment) string {
	if p.Kind != store.PaymentCharge || p.PeriodStart == nil || p.PeriodEnd == nil {
		return p.Note
	}
	what := p.Item + ", " + p.PeriodStart.UTC().Format(time.DateOnly) + " to " +
		p.PeriodEnd.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	if p.Note != "" {
		what += ": " + p.Note
	}
	return what
}

// printCharges adds an organisation column when orgNames is set. hasCard
// says whether the organisation has a card to charge, and is ignored with
// orgNames.
func printCharges(w *table, list []store.RecurringCharge, hasCard bool, orgNames map[string]string) {
	if len(list) == 0 {
		printNone(w, "recurring charges", "")
		return
	}
	head := "ID\tNAME\tAMOUNT\tEVERY\tNEXT\tSTATE"
	if orgNames != nil {
		head = "ORG\t" + head
	}
	w.header(head)
	now := time.Now()
	for _, c := range list {
		if orgNames != nil {
			_, _ = fmt.Fprintf(w, "%s\t", labelled(orgNames, c.OrgID))
		}
		state := "charged to the saved card then"
		switch {
		case c.Error != "":
			state = style.warn("the card was declined: " + c.Error)
		case orgNames == nil && !hasCard && now.Before(c.DueAt):
			state = style.warn("no saved card: pay it before then")
		case orgNames == nil && !hasCard:
			state = style.warn("due, and no saved card: calls are refused")
		case now.After(c.DueAt):
			state = "due"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", c.ID, c.Name,
			policy.FormatMoney(c.AmountMicros), c.Every, c.DueAt.UTC().Format(time.DateOnly), state)
	}
}

func (r *billingRun) charges(ctx context.Context) error {
	org, err := orgIfGiven(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	charges, err := list[store.RecurringCharge](ctx, r.c,
		withQuery("/v1/billing/charges", map[string]string{"org_id": org}))
	if err != nil {
		return err
	}
	if r.asJSON {
		return out(true, charges, nil)
	}
	// One organisation's charges say whether its card can pay them.
	if org != "" || !spansOrgs(charges, func(c store.RecurringCharge) string { return c.OrgID }) {
		hasCard := true
		if len(charges) > 0 {
			res, err := r.creditAccount(ctx, charges[0].OrgID)
			if err != nil {
				return err
			}
			hasCard = res.Account.Card != nil
		}
		return out(false, charges, func(w *table) { printCharges(w, charges, hasCard, nil) })
	}
	names, err := orgNames(ctx, r.c)
	if err != nil {
		return err
	}
	return out(false, charges, func(w *table) { printCharges(w, charges, false, names) })
}

func (r *billingRun) addCharge(ctx context.Context) error {
	switch {
	case r.name == "":
		return errors.New("--name is required: it says what the charge pays for")
	case r.every == "":
		return errors.New("--every is required: month or year")
	}
	amount, err := r.amountMicros()
	if err != nil {
		return err
	}
	orgID, err := r.requiredOrg(ctx, "the organisation to charge")
	if err != nil {
		return err
	}
	body := map[string]any{
		"org_id": orgID, "name": r.name, "amount_micros": amount, "every": r.every,
	}
	if r.start != "" {
		body["starts_on"] = r.start
	}
	return doOut(ctx, r.c, "POST", "/v1/billing/charges", body, r.asJSON,
		func(w *table, c store.RecurringCharge) {
			_, _ = fmt.Fprintf(w, "%s is charged %s every %s from %s, plus VAT and a transaction fee.\n",
				c.OrgID, policy.FormatMoney(c.AmountMicros), c.Every, c.StartsOn)
			_, _ = fmt.Fprintln(w, "Without a saved card, its calls are refused from that day "+
				"until an administrator pays.")
		})
}

func (r *billingRun) endCharge(ctx context.Context) error {
	if !r.yes {
		if err := r.confirmEnd(ctx, r.fs.Arg(0)); err != nil {
			return err
		}
	}
	return doOut(ctx, r.c, "DELETE", "/v1/billing/charges/"+url.PathEscape(r.fs.Arg(0)), nil,
		r.asJSON, func(w *table, _ map[string]any) {
			_, _ = fmt.Fprintln(w, "The charge has ended: no further period is charged.")
		})
}

func (r *billingRun) payCharge(ctx context.Context) error {
	return r.checkout(ctx, "/v1/billing/charges/"+url.PathEscape(r.fs.Arg(0))+"/pay", nil,
		paymentNote, "The card is saved for the periods after")
}

// checkout starts a card payment. what names what is paid for, and after says
// what happens once it is paid.
func (r *billingRun) checkout(ctx context.Context, path string, body any,
	what func(store.Payment) string, after string,
) error {
	type started struct {
		Payment store.Payment `json:"payment"`
		URL     string        `json:"url"`
	}
	res, raw, err := doRaw[started](ctx, r.c, "POST", path, body)
	if err != nil {
		return err
	}
	if r.asJSON {
		return out(true, raw, nil)
	}
	// The address alone on stdout, so it can go straight to a browser.
	pm := res.Payment
	fmt.Fprintf(os.Stderr, "Pay %s: %s, %s VAT and a %s transaction fee, on PostFinance "+
		"Checkout. %s:\n",
		policy.FormatMoney(pm.AmountMicros+pm.VATMicros+pm.FeeMicros), what(pm),
		policy.FormatMoney(pm.VATMicros), policy.FormatMoney(pm.FeeMicros), after)
	fmt.Println(res.URL)
	return nil
}

func (r *billingRun) amountMicros() (int64, error) {
	if !given(r.fs, "amount") {
		return 0, fmt.Errorf("--amount is required, in CHF (see: keera help billing %s)", r.verb)
	}
	return micros(r.amount), nil
}

func (r *billingRun) topUp(ctx context.Context) error {
	amount, err := r.amountMicros()
	if err != nil {
		return err
	}
	path, err := r.account(ctx, "/v1/billing/topups")
	if err != nil {
		return err
	}
	body := map[string]any{"amount_micros": amount, "save_card": r.saveCard}
	return r.checkout(ctx, path, body, func(pm store.Payment) string {
		return policy.FormatMoney(pm.AmountMicros) + " credit"
	}, "The credit is added once the payment is through")
}

func (r *billingRun) autoTopUp(ctx context.Context) error {
	var below, amount int64
	switch {
	case r.off && (given(r.fs, "below") || given(r.fs, "amount")):
		return errors.New("--off takes neither --below nor --amount")
	case r.off:
	case !given(r.fs, "below") || !given(r.fs, "amount"):
		return errors.New("give --below and --amount, such as --below 50 --amount 200, or --off")
	default:
		below, amount = micros(r.below), micros(r.amount)
	}
	path, err := r.account(ctx, "/v1/billing/account")
	if err != nil {
		return err
	}
	body := map[string]int64{"topup_below_micros": below, "topup_micros": amount}
	return doOut(ctx, r.c, "PATCH", path, body, r.asJSON, func(w *table, a store.CreditAccount) {
		if a.TopUpMicros == 0 {
			_, _ = fmt.Fprintln(w, "The automatic top-up is off.")
			return
		}
		_, _ = fmt.Fprintf(w, "Below %s, the saved card is charged %s.\n",
			policy.FormatMoney(a.TopUpBelowMicros), policy.FormatMoney(a.TopUpMicros))
		if a.Card == nil {
			_, _ = fmt.Fprintln(w, style.warn("There is no saved card yet: "+
				"'keera billing topup --save-card' saves one."))
		}
	})
}

// addressFlags are the flags that change the billing address.
var addressFlags = []string{"name", "street", "postcode", "city", "country", "vat-number"}

// billingAddress prints the billing address, or changes it. The lines not
// given stay as they are.
func (r *billingRun) billingAddress(ctx context.Context) error {
	orgID, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	res, err := r.creditAccount(ctx, orgID)
	if err != nil {
		return err
	}
	changed := slices.ContainsFunc(addressFlags, func(f string) bool { return given(r.fs, f) })
	// PostFinance holds the address. Without it, the lines not given would
	// be lost.
	if res.Account.AddressError != "" && !r.remove {
		return errors.New(res.Account.AddressError)
	}
	if !changed && !r.remove {
		return out(r.asJSON, res.Account.BillingAddress, func(w *table) {
			printAddress(w, res.Account)
		})
	}
	if changed && r.remove {
		return errors.New("give --remove alone, or the lines to change")
	}
	var body map[string]any
	if r.remove {
		body = map[string]any{"billing_address": nil}
	} else {
		a := cmp.Or(res.Account.BillingAddress, &store.Address{})
		r.address.Name = r.name
		for _, f := range []struct {
			flag     string
			from, to *string
		}{
			{"name", &r.address.Name, &a.Name},
			{"street", &r.address.Street, &a.Street},
			{"postcode", &r.address.Postcode, &a.Postcode},
			{"city", &r.address.City, &a.City},
			{"country", &r.address.Country, &a.Country},
			{"vat-number", &r.address.VATNumber, &a.VATNumber},
		} {
			if given(r.fs, f.flag) {
				*f.to = *f.from
			}
		}
		body = map[string]any{"billing_address": a}
	}
	return doOut(ctx, r.c, "PATCH", inOrg("/v1/billing/account", orgID), body, r.asJSON,
		func(w *table, a store.CreditAccount) {
			if a.BillingAddress == nil {
				_, _ = fmt.Fprintln(w, "The billing address is removed. New receipts carry none.")
				return
			}
			_, _ = fmt.Fprintln(w, "New receipts are made out to:")
			printAddress(w, a)
		})
}

func printAddress(w *table, a store.CreditAccount) {
	if a.BillingAddress == nil {
		_, _ = fmt.Fprintln(w, "There is no billing address: receipts carry none. "+
			"'keera billing address --name ... --street ... --postcode ... --city ... --country CH' adds one.")
		return
	}
	for _, line := range addressLines(*a.BillingAddress) {
		_, _ = fmt.Fprintln(w, "  "+line)
	}
}

// addressLines is an address as it stands on a letter.
func addressLines(a store.Address) []string {
	lines := []string{a.Name, a.Street, a.Postcode + " " + a.City, a.Country}
	if a.VATNumber != "" {
		lines = append(lines, "VAT "+a.VATNumber)
	}
	return lines
}

func (r *billingRun) forgetCard(ctx context.Context) error {
	orgID, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	if !r.yes {
		if err := r.confirmForget(ctx, orgID); err != nil {
			return err
		}
	}
	return doOut(ctx, r.c, "DELETE", inOrg("/v1/billing/account/card", orgID), nil, r.asJSON,
		func(w *table, _ map[string]any) {
			_, _ = fmt.Fprintln(w, "The saved card is forgotten, and the automatic top-up stops with it.")
		})
}

func (r *billingRun) grant(ctx context.Context) error {
	amount, err := r.amountMicros()
	if err != nil {
		return err
	}
	if r.note == "" {
		return errors.New("--note is required: it tells the organisation why")
	}
	orgID, err := r.requiredOrg(ctx, "credit is granted to one organisation")
	if err != nil {
		return err
	}
	body := map[string]any{"org_id": orgID, "amount_micros": amount, "note": r.note}
	return doOut(ctx, r.c, "POST", "/v1/billing/grants", body, r.asJSON, func(w *table, p store.Payment) {
		_, _ = fmt.Fprintf(w, "Granted %s to %s.\n", policy.FormatMoney(p.AmountMicros), p.OrgID)
	})
}

func (r *billingRun) invoiced(ctx context.Context) error {
	orgID, err := r.requiredOrg(ctx, "the organisation billed by invoice")
	if err != nil {
		return err
	}
	on := !r.off
	path, body := inOrg("/v1/billing/account", orgID), map[string]bool{"invoiced": on}
	return doOut(ctx, r.c, "PATCH", path, body, r.asJSON, func(w *table, a store.CreditAccount) {
		if on {
			_, _ = fmt.Fprintf(w, "%s is billed by invoice: it may use the keys without credit.\n", a.OrgID)
			return
		}
		_, _ = fmt.Fprintf(w, "%s pays in advance again.\n", a.OrgID)
	})
}

// paymentsMax is the most payments the server lists at once.
const paymentsMax = 500

func (r *billingRun) payments(ctx context.Context) error {
	if err := checkLimit(r.limit, paymentsMax); err != nil {
		return err
	}
	org, err := orgIfGiven(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	payments, err := list[store.Payment](ctx, r.c, withQuery("/v1/billing/payments",
		map[string]string{"org_id": org, "limit": strconv.Itoa(r.limit), "before": r.before}))
	if err != nil {
		return err
	}
	var names map[string]string
	if r.org == "" && !r.asJSON && spansOrgs(payments, func(p store.Payment) string { return p.OrgID }) {
		var err error
		if names, err = orgNames(ctx, r.c); err != nil {
			return err
		}
	}
	return out(r.asJSON, payments, func(w *table) {
		printPayments(w, payments, names)
		// A full page may have older payments behind it.
		if len(payments) == r.limit {
			_, _ = fmt.Fprintf(w, "\nOlder payments: %s\n",
				style.cmd("keera billing payments --before "+payments[len(payments)-1].ID))
		}
	})
}

// receipt saves the invoice PostFinance renders for a paid payment.
func (r *billingRun) receipt(ctx context.Context) error {
	paymentID := r.fs.Arg(0)
	pdf, header, err := r.c.fetch(ctx, "GET", "/v1/billing/payments/"+url.PathEscape(paymentID)+"/receipt", nil)
	if err != nil {
		return err
	}
	if r.output == "-" {
		_, err := os.Stdout.Write(pdf)
		return err
	}
	file := cmp.Or(r.output, receiptName(header), "keera-receipt-"+paymentID+".pdf")
	if err := os.WriteFile(file, pdf, 0o644); err != nil {
		return err
	}
	fmt.Println("Saved the receipt to " + file + ".")
	return nil
}

// receiptName uses the server's name for the receipt, as the panel's download
// does. Only the base is kept, so the file stays in the current directory.
func receiptName(h http.Header) string {
	_, params, err := mime.ParseMediaType(h.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	name := filepath.Base(params["filename"])
	if name == "." || name == "/" || name == ".." {
		return ""
	}
	return name
}

// spansOrgs reports whether list holds rows of more than one organisation.
func spansOrgs[T any](list []T, orgOf func(T) string) bool {
	for _, v := range list {
		if orgOf(v) != orgOf(list[0]) {
			return true
		}
	}
	return false
}

// requiredOrg resolves --org for a verb that must name the organisation. why
// says what it is for.
func (r *billingRun) requiredOrg(ctx context.Context, why string) (string, error) {
	if r.orgFlag == "" {
		return "", errors.New("--org is required: " + why)
	}
	return resolveOrg(ctx, r.c, r.orgFlag)
}
