package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// CreditAccount is an organisation's credit for the deployment's provider
// keys, in CHF. See https://docs.keera.ch/manage/billing/.
type CreditAccount struct {
	OrgID         string `json:"org_id"`
	BalanceMicros int64  `json:"balance_micros"`
	// The automatic top-up: below TopUpBelowMicros, the saved card is charged
	// TopUpMicros. Zero is off.
	TopUpBelowMicros int64 `json:"topup_below_micros"`
	TopUpMicros      int64 `json:"topup_micros"`
	// CardToken is PostFinance's token for the saved card. Card is how it is
	// shown, nil without one.
	CardToken int64      `json:"-"`
	Card      *SavedCard `json:"card,omitempty"`
	// TopUpError is why the last automatic top-up failed. Until it is
	// cleared, no other is tried.
	TopUpError string `json:"topup_error,omitempty"`
	// Invoiced lets the organisation use the keys without credit.
	Invoiced bool `json:"invoiced"`
	// BillingAddress is what receipts are made out to, nil for none. The
	// store never fills it: the control plane reads it from PostFinance.
	// AddressError says why it could not.
	BillingAddress *Address `json:"billing_address,omitempty"`
	AddressError   string   `json:"billing_address_error,omitempty"`
}

type SavedCard struct {
	Label     string     `json:"label"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

const creditColumns = `org_id, balance_micros, topup_below_micros, topup_micros,
	card_token, card_label, card_expires, topup_error, invoiced`

func scanCredit(r row) (CreditAccount, error) {
	var (
		a       CreditAccount
		token   *int64
		label   *string
		expires *time.Time
		topUp   *string
	)
	err := r.Scan(&a.OrgID, &a.BalanceMicros, &a.TopUpBelowMicros, &a.TopUpMicros,
		&token, &label, &expires, &topUp, &a.Invoiced)
	if token != nil {
		a.CardToken = *token
		a.Card = &SavedCard{ExpiresAt: expires}
		if label != nil {
			a.Card.Label = *label
		}
	}
	if topUp != nil {
		a.TopUpError = *topUp
	}
	return a, err
}

// CreditAccount reads an organisation's credit, zero if it never had any.
func (s *Store) CreditAccount(ctx context.Context, orgID string) (CreditAccount, error) {
	a, err := scanCredit(s.pool.QueryRow(ctx,
		`SELECT `+creditColumns+` FROM credit_accounts WHERE org_id = $1`, orgID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CreditAccount{OrgID: orgID}, nil
	}
	return a, err
}

// CreditRow is what the gateway needs of an account to admit a request.
type CreditRow struct {
	OrgID         string
	BalanceMicros int64
	Invoiced      bool
	// ChargeDueAt is when the first recurring charge the saved card cannot
	// pay falls due: there is no card, or it was declined. From then on,
	// every call is refused. Zero when there is none.
	ChargeDueAt time.Time
}

// creditRows selects what the gateway needs of each account to admit a request.
const creditRows = `
	SELECT a.org_id, a.balance_micros, a.invoiced,
	       (SELECT min(` + chargeDue + `) FROM recurring_charges c
	        WHERE c.org_id = a.org_id AND (a.card_token IS NULL OR c.error IS NOT NULL))
	FROM credit_accounts a`

// LoadCredit reads every organisation's balance. An organisation without a
// row has none. Creating a recurring charge creates the row.
func (s *Store) LoadCredit(ctx context.Context) ([]CreditRow, error) {
	return queryAll(ctx, s.pool, scanCreditRow, creditRows)
}

// CreditRowOf is LoadCredit for one organisation. An organisation without
// an account has a zero row.
func (s *Store) CreditRowOf(ctx context.Context, orgID string) (CreditRow, error) {
	c, err := scanCreditRow(s.pool.QueryRow(ctx, creditRows+` WHERE a.org_id = $1`, orgID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CreditRow{OrgID: orgID}, nil
	}
	return c, err
}

func scanCreditRow(r row) (CreditRow, error) {
	var (
		c   CreditRow
		due *time.Time
	)
	err := r.Scan(&c.OrgID, &c.BalanceMicros, &c.Invoiced, &due)
	if due != nil {
		c.ChargeDueAt = *due
	}
	return c, err
}

// CreditSettings changes an account. A nil field is left as it is.
type CreditSettings struct {
	TopUpBelowMicros *int64
	TopUpMicros      *int64
	Invoiced         *bool
}

// UpdateCredit changes an account's settings. Changing the automatic top-up
// clears the reason the last one failed, so it is tried again.
func (s *Store) UpdateCredit(ctx context.Context, orgID string, c CreditSettings) (CreditAccount, error) {
	topUp := c.TopUpBelowMicros != nil || c.TopUpMicros != nil
	return scanCredit(s.pool.QueryRow(ctx, `
		INSERT INTO credit_accounts (org_id, topup_below_micros, topup_micros, invoiced)
		VALUES ($1, coalesce($2::bigint, 0), coalesce($3::bigint, 0), coalesce($4, false))
		ON CONFLICT (org_id) DO UPDATE SET
			topup_below_micros = coalesce($2::bigint, credit_accounts.topup_below_micros),
			topup_micros = coalesce($3::bigint, credit_accounts.topup_micros),
			invoiced = coalesce($4, credit_accounts.invoiced),
			topup_error = CASE WHEN $5 THEN NULL ELSE credit_accounts.topup_error END,
			updated_at = now()
		RETURNING `+creditColumns,
		orgID, c.TopUpBelowMicros, c.TopUpMicros, c.Invoiced, topUp))
}

// ForgetCard removes the saved card and returns its token, zero for none, so
// PostFinance can forget it too. It also turns off the automatic top-up, so
// the next saved card does not restart it unasked.
func (s *Store) ForgetCard(ctx context.Context, orgID string) (int64, error) {
	return forgetCard(ctx, s.pool, orgID)
}

func forgetCard(ctx context.Context, q querier, orgID string) (int64, error) {
	var token *int64
	err := q.QueryRow(ctx, `
		UPDATE credit_accounts a SET card_token = NULL, card_label = NULL,
			card_expires = NULL, topup_below_micros = 0, topup_micros = 0, updated_at = now()
		FROM (SELECT org_id, card_token FROM credit_accounts WHERE org_id = $1) old
		WHERE a.org_id = old.org_id RETURNING old.card_token`, orgID).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil || token == nil {
		return 0, err
	}
	return *token, nil
}

// DueTopUps lists the accounts whose balance has fallen below their automatic
// top-up, which have a card to charge and no top-up under way or in the last
// ten minutes.
func (s *Store) DueTopUps(ctx context.Context, limit int) ([]CreditAccount, error) {
	return queryAll(ctx, s.pool, scanCredit, `
		SELECT a.org_id, a.balance_micros, a.topup_below_micros, a.topup_micros,
		       a.card_token, a.card_label, a.card_expires, a.topup_error, a.invoiced
		FROM credit_accounts a
		-- A deleted organisation's card is not charged.
		JOIN orgs o ON o.id = a.org_id
		WHERE `+topUpIsDue+`
		ORDER BY a.org_id LIMIT $1`, limit)
}

// topUpIsDue holds for an account a that DueTopUps lists. CreatePayment
// checks it again, as the list may be stale.
const topUpIsDue = `a.card_token IS NOT NULL AND a.topup_micros > 0
	AND a.balance_micros < a.topup_below_micros
	AND a.topup_error IS NULL AND NOT a.invoiced
	AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.org_id = a.org_id
	                AND p.kind = 'auto' AND p.state = 'pending')
	-- At most one every ten minutes, whatever happened to the last: a
	-- balance driven far below zero is not paid off by a run of charges.
	AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.org_id = a.org_id
	                AND p.kind = 'auto' AND p.ts > now() - interval '10 minutes')`

// PaymentKind says where money came from.
type PaymentKind string

const (
	PaymentTopUp PaymentKind = "topup"
	PaymentAuto  PaymentKind = "auto"
	PaymentGrant PaymentKind = "grant"
	// PaymentCharge pays one period of a recurring charge. It adds no
	// credit. SaveCard tells the two ways apart: an administrator paid it on
	// the payment page, saving the card, or else the saved card was charged.
	PaymentCharge PaymentKind = "charge"
)

// PaymentState is how far a payment got.
type PaymentState string

const (
	PaymentPending PaymentState = "pending"
	PaymentPaid    PaymentState = "paid"
	PaymentFailed  PaymentState = "failed"
)

// Payment is money into a credit account.
type Payment struct {
	ID           string      `json:"id"`
	OrgID        string      `json:"org_id"`
	CreatedAt    time.Time   `json:"created_at"`
	Kind         PaymentKind `json:"kind"`
	AmountMicros int64       `json:"amount_micros"`
	VATMicros    int64       `json:"vat_micros"`
	// FeeMicros is the transaction fee charged on top. It is not credited.
	FeeMicros int64        `json:"fee_micros"`
	State     PaymentState `json:"state"`
	SaveCard  bool         `json:"save_card,omitempty"`
	// TransactionID is PostFinance's, zero on a grant.
	TransactionID int64      `json:"transaction_id,omitempty"`
	Actor         string     `json:"actor"`
	Note          string     `json:"note,omitempty"`
	SettledAt     *time.Time `json:"settled_at,omitempty"`
	// A charge's: the recurring charge, its name, and the period it pays.
	ChargeID    string     `json:"charge_id,omitempty"`
	Item        string     `json:"item,omitempty"`
	PeriodStart *time.Time `json:"period_start,omitempty"`
	PeriodEnd   *time.Time `json:"period_end,omitempty"`
}

// OnSavedCard reports whether the payment charges a saved card, with nobody
// on the payment page. PendingPayments tells them apart the same way.
func (p Payment) OnSavedCard() bool {
	return p.Kind == PaymentAuto || p.Kind == PaymentCharge && !p.SaveCard
}

const paymentColumns = `id, org_id, ts, kind, micros, vat_micros, fee_micros, state, save_card,
	transaction_id, actor, note, settled_at, charge_id, item, period_start, period_end`

func scanPayment(r row) (Payment, error) {
	var (
		p                  Payment
		tx                 *int64
		note, charge, item *string
	)
	err := r.Scan(&p.ID, &p.OrgID, &p.CreatedAt, &p.Kind, &p.AmountMicros, &p.VATMicros, &p.FeeMicros, &p.State,
		&p.SaveCard, &tx, &p.Actor, &note, &p.SettledAt, &charge, &item, &p.PeriodStart, &p.PeriodEnd)
	if tx != nil {
		p.TransactionID = *tx
	}
	p.Note, p.ChargeID, p.Item = deref(note), deref(charge), deref(item)
	return p, notFound(err)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ErrTopUpUnderway means a charge of the saved card is no longer due: another
// automatic top-up for the organisation, or another charge for the same
// period of a recurring charge, is under way or was made already. For a
// recurring charge paid on the page, it means the saved card is being charged.
var ErrTopUpUnderway = errors.New("store: an automatic top-up is under way")

// CreatePayment records a payment that has not been paid yet. A charge of a
// saved card is recorded only while it is still due. Replicas' payment rounds
// can overlap, so another may have charged it since it was listed.
func (s *Store) CreatePayment(ctx context.Context, p Payment) error {
	from := ""
	switch {
	case p.Kind == PaymentAuto:
		from = `FROM credit_accounts a JOIN orgs o ON o.id = a.org_id
			WHERE a.org_id = $2 AND ` + topUpIsDue
	case p.Kind == PaymentCharge && !p.SaveCard:
		from = `FROM recurring_charges c JOIN credit_accounts a ON a.org_id = c.org_id
			WHERE c.id = $9 AND c.org_id = $2 AND ` + chargeDue + ` = $11 AND ` + chargeIsDue
	case p.Kind == PaymentCharge:
		// Paying on the page while the saved card is being charged would pay
		// the period twice.
		from = `WHERE NOT EXISTS (SELECT 1 FROM payments p WHERE p.kind = 'charge' AND p.charge_id = $9
			AND p.state = 'pending' AND NOT p.save_card)`
	}
	// The casts name the types a SELECT cannot infer.
	tag, err := s.pool.Exec(ctx, `INSERT INTO payments (id, org_id, kind, micros, vat_micros,
		fee_micros, state, save_card, actor, charge_id, item, period_start, period_end)
		SELECT $1::text, $2::text, $3::text, $4::bigint, $5::bigint, $6::bigint, 'pending',
		       $7::boolean, $8::text, $9::text, $10::text, $11::timestamptz, $12::timestamptz `+from,
		p.ID, p.OrgID, p.Kind, p.AmountMicros, p.VATMicros, p.FeeMicros, p.SaveCard, p.Actor,
		nullable(p.ChargeID), nullable(p.Item), p.PeriodStart, p.PeriodEnd)
	if uniqueOn(err, "payments_one_auto_idx") || uniqueOn(err, "payments_one_charge_idx") {
		return ErrTopUpUnderway
	}
	if err == nil && tag.RowsAffected() == 0 {
		return ErrTopUpUnderway
	}
	return err
}

// SetTransaction ties a pending payment to PostFinance's transaction.
func (s *Store) SetTransaction(ctx context.Context, paymentID string, transactionID int64) error {
	return s.execOne(ctx, `UPDATE payments SET transaction_id = $2
		WHERE id = $1 AND state = 'pending'`, paymentID, transactionID)
}

// Grant adds or removes credit without a payment. It is paid at once.
func (s *Store) Grant(ctx context.Context, p Payment) (out Payment, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		out, err = scanPayment(tx.QueryRow(ctx, `INSERT INTO payments (id, org_id, kind, micros,
			state, actor, note, settled_at) VALUES ($1,$2,$3,$4,'paid',$5,$6,now())
			RETURNING `+paymentColumns, p.ID, p.OrgID, PaymentGrant, p.AmountMicros, p.Actor,
			nullable(p.Note)))
		if err != nil {
			return err
		}
		return addCredit(ctx, tx, p.OrgID, p.AmountMicros)
	})
	if err != nil {
		return Payment{}, err
	}
	return out, nil
}

func addCredit(ctx context.Context, tx pgx.Tx, orgID string, micros int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO credit_accounts (org_id, balance_micros) VALUES ($1, $2)
		ON CONFLICT (org_id) DO UPDATE
		SET balance_micros = credit_accounts.balance_micros + $2, updated_at = now()`,
		orgID, micros)
	return err
}

// Settlement is how a pending payment ended.
type Settlement struct {
	Paid bool
	// Note is why it failed.
	Note string
	// Card is the card the payment saved, with Token set, or nil.
	Card *SavedCard
	// Token is PostFinance's token for Card.
	Token int64
	// Retry says a failed automatic top-up was not the card's fault, so the
	// next one is still tried.
	Retry bool
}

// Settled is what Settle did.
type Settled struct {
	Payment Payment
	// Ended is false when the payment had ended already, so a webhook and a
	// poll together credit it once.
	Ended bool
	// OldToken is the card a newly saved one replaced, for PostFinance to
	// forget.
	OldToken int64
	// Lifted is set when the payment lifted the organisation's limit.
	Lifted bool
	// Twice is set when a charge paid a period that was paid already, so
	// the operator can refund one.
	Twice bool
}

// Settle ends a pending payment. A paid one adds its credit or pays its
// period, saves its card, clears failed top-ups and charges, and lifts the
// organisation's limit; a failed charge of the saved card stops the next. A
// failed payment that is paid after all is credited too.
func (s *Store) Settle(ctx context.Context, paymentID string, how Settlement) (Settled, error) {
	state := PaymentFailed
	if how.Paid {
		state = PaymentPaid
	}
	var out Settled
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		p, err := scanPayment(tx.QueryRow(ctx, `UPDATE payments SET state = $2, note = $3,
			settled_at = now() WHERE id = $1 AND (state = 'pending' OR (state = 'failed' AND $4))
			RETURNING `+paymentColumns,
			paymentID, state, nullable(how.Note), how.Paid))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		out.Payment, out.Ended = p, true
		switch {
		case how.Paid:
			if p.Kind == PaymentCharge {
				if out.Twice, err = payPeriod(ctx, tx, p); err != nil {
					return err
				}
			} else if err := addCredit(ctx, tx, p.OrgID, p.AmountMicros); err != nil {
				return err
			}
			// Paying once lifts the limit. A grant does not: it is not the
			// organisation's money.
			tag, err := tx.Exec(ctx, "UPDATE orgs SET limited = false WHERE id = $1 AND limited",
				p.OrgID)
			if err != nil {
				return err
			}
			out.Lifted = tag.RowsAffected() > 0
			if _, err := tx.Exec(ctx, `UPDATE recurring_charges SET error = NULL
				WHERE org_id = $1`, p.OrgID); err != nil {
				return err
			}
			// A charge's payment may be the account's first.
			var old *int64
			if err := tx.QueryRow(ctx, `INSERT INTO credit_accounts (org_id) VALUES ($1)
				ON CONFLICT (org_id) DO UPDATE SET topup_error = NULL
				RETURNING card_token`, p.OrgID).Scan(&old); err != nil {
				return err
			}
			if how.Card != nil && how.Token != 0 {
				if _, err := tx.Exec(ctx, `UPDATE credit_accounts SET card_token = $2,
					card_label = $3, card_expires = $4 WHERE org_id = $1`,
					p.OrgID, how.Token, how.Card.Label, how.Card.ExpiresAt); err != nil {
					return err
				}
				if old != nil && *old != how.Token {
					out.OldToken = *old
				}
			}
		case p.Kind == PaymentAuto && !how.Retry:
			if _, err := tx.Exec(ctx, `UPDATE credit_accounts SET topup_error = $2
				WHERE org_id = $1`, p.OrgID, how.Note); err != nil {
				return err
			}
		case p.Kind == PaymentCharge && !p.SaveCard && !how.Retry:
			if _, err := tx.Exec(ctx, `UPDATE recurring_charges SET error = $2
				WHERE id = $1`, p.ChargeID, how.Note); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Settled{}, err
	}
	if !out.Ended {
		// It had ended already.
		out.Payment, err = s.Payment(ctx, paymentID)
	}
	return out, err
}

func (s *Store) Payment(ctx context.Context, id string) (Payment, error) {
	return scanPayment(s.pool.QueryRow(ctx,
		`SELECT `+paymentColumns+` FROM payments WHERE id = $1`, id))
}

func (s *Store) PaymentByTransaction(ctx context.Context, transactionID int64) (Payment, error) {
	return scanPayment(s.pool.QueryRow(ctx,
		`SELECT `+paymentColumns+` FROM payments WHERE transaction_id = $1`, transactionID))
}

// ListPayments lists an organisation's payments, newest first. An empty
// orgID lists every organisation's. before is the id the previous page ended
// on, or empty for the newest.
func (s *Store) ListPayments(ctx context.Context, orgID, before string, limit int) ([]Payment, error) {
	return queryAll(ctx, s.pool, scanPayment, `SELECT `+paymentColumns+` FROM payments
		WHERE ($1 = '' OR org_id = $1)
		  AND ($3 = '' OR (ts, id) < (SELECT ts, id FROM payments WHERE id = $3))
		ORDER BY ts DESC, id DESC LIMIT $2`,
		orgID, pageLimit(limit, 50, 500), before)
}

// PendingPaymentsOf lists one organisation's payments still pending that
// started after since, newest first.
func (s *Store) PendingPaymentsOf(ctx context.Context, orgID string, since time.Time, limit int,
) ([]Payment, error) {
	return queryAll(ctx, s.pool, scanPayment, `SELECT `+paymentColumns+` FROM payments
		WHERE org_id = $1 AND state = 'pending' AND ts >= $2
		ORDER BY ts DESC LIMIT $3`, orgID, since, limit)
}

// PendingPayments lists the payments still pending that started between
// since and before, oldest first, and every charge of a saved card still
// pending from before that.
func (s *Store) PendingPayments(ctx context.Context, since, before time.Time, limit int) ([]Payment, error) {
	return queryAll(ctx, s.pool, scanPayment, `SELECT `+paymentColumns+` FROM payments
		WHERE state = 'pending' AND ts < $2
		  AND (ts >= $1 OR kind = 'auto' OR (kind = 'charge' AND NOT save_card))
		ORDER BY ts LIMIT $3`, since, before, limit)
}
