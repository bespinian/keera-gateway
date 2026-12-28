package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/ratelimit"
)

// admit checks the rate limits, credit and budgets. A request let through
// counts against the daily and monthly limits.
func (s *Server) admit(c *call, b *body) bool {
	c.now = time.Now()
	if !s.admitted(c, b) {
		return false
	}
	c.scopes = append(c.scopes, c.res.Quotas...)
	s.budgets.StartRequest(c.res.Quotas, c.now)
	return true
}

func (s *Server) admitted(c *call, b *body) bool {
	if ref, ok := s.checkAccess(c.res, s.callFilters(c), c.now); !ok {
		s.refuse(c, ref)
		return false
	}
	if s.billed(c) {
		if ref := s.unrecorded(); ref != nil {
			s.refuse(c, *ref)
			return false
		}
		var err error
		if c.held, err = s.budgets.HoldCredit(c.res.Key.OrgID, s.creditHold(c, c.sent(b))); err != nil {
			s.refuse(c, paymentRefusal("credit_exhausted", err))
			return false
		}
	}
	// A subscription pays for the model, so only filters spend the
	// organisation's money. Without them no budget applies.
	if c.model.Subscription && len(c.res.Filters) == 0 {
		return true
	}
	if ref, ok := s.checkBudgets(c, c.res.Scopes); !ok {
		s.refuse(c, ref)
		return false
	}
	return true
}

// checkBudgets checks the budgets of scopes. A spent budget with a throttle
// lets the request through at the throttle's rate. Like checkRates, it only
// decides.
func (s *Server) checkBudgets(c *call, scopes []policy.Scope) (refusal, bool) {
	ref, throttled, ok := s.checkSpend(c.r.Context(), scopes, c.now)
	if !ok {
		return ref, false
	}
	c.throttled = append(c.throttled, throttled...)
	for _, sc := range throttled {
		// A note, so the request log says why spend went past the budget.
		c.ev.Note = appendNote(c.ev.Note, "the "+string(sc.Type)+"'s "+string(sc.Period)+
			" budget is spent, so the request went through its throttle")
	}
	return refusal{}, true
}

// checkSpend checks the budgets of scopes, and returns the spent ones that
// let the request through on their throttle. Each scope is asked on its own,
// so a spent budget without a throttle refuses whatever the others allow.
func (s *Server) checkSpend(ctx context.Context, scopes []policy.Scope, now time.Time,
) (_ refusal, throttled []policy.Scope, _ bool) {
	for i := range scopes {
		err := s.budgets.Allow(scopes[i:i+1], now)
		if err == nil {
			continue
		}
		over, ok := errors.AsType[*policy.ErrBudgetExceeded](err)
		if !ok {
			// Any other error from the budgeter is a bug.
			s.log.Error("unexpected budget error", "error", err, httpx.LogIDs(ctx))
			return paymentRefusal("budget_exceeded", err), nil, false
		}
		if !over.Scope.Throttled() {
			return paymentRefusal("budget_exceeded", err), nil, false
		}
		throttled = append(throttled, over.Scope)
	}
	if len(throttled) == 0 {
		return refusal{}, nil, true
	}
	if ref, ok := s.checkThrottles(throttled, now); !ok {
		return ref, nil, false
	}
	return refusal{}, throttled, true
}

// checkAccess runs the checks every model call and tool call passes, in this
// order. Like checkRates, it only decides.
func (s *Server) checkAccess(res *policy.Resolved, filters []string, now time.Time) (refusal, bool) {
	// The charge pays for the organisation's use of the deployment, not for
	// one model.
	if err := s.budgets.ChargesPaid(res.Key.OrgID, now); err != nil {
		return paymentRefusal("charge_due", err), false
	}
	if why := s.filterOutside(res, filters); why != "" {
		return locationRefusal(why), false
	}
	if ref, ok := s.checkRates(res.Scopes, now); !ok {
		return ref, false
	}
	return s.checkQuotas(res.Quotas, now)
}

// checkRates checks the rate limits of every scope, so org-wide and per-key
// limits both hold. All are decided at once: charging outer scopes and then
// refusing at an inner one would spend allowance on a request never sent.
// Outer scopes come first, and requests before tokens, so the reported limit
// is the one an administrator expects. It only decides; refuse answers.
func (s *Server) checkRates(scopes []policy.Scope, now time.Time) (refusal, bool) {
	reqs := make([]ratelimit.Requirement, 0, len(scopes)*2)
	for _, sc := range scopes {
		reqs = append(reqs,
			ratelimit.Requirement{Key: bucketKey(sc, "rpm"), PerMinute: sc.RPM, Take: true},
			tpmBucket(sc))
	}
	i := s.limiter.Admit(reqs, now)
	if i < 0 {
		return refusal{}, true
	}
	// Each scope has two buckets, requests then tokens, as in checkThrottles.
	sc := scopes[i/2]
	limit, unit, code := sc.RPM, "requests", "rate_limit_exceeded"
	if i%2 == 1 {
		limit, unit, code = sc.TPM, "tokens", "token_rate_limit_exceeded"
	}
	return refusal{
		status: http.StatusTooManyRequests,
		typ:    "rate_limit_error", code: code,
		msg: fmt.Sprintf("%s is over its rate limit of %d %s per minute",
			sc.Type.Possessive(), limit, unit),
		advise: true,
		retry:  s.limiter.Retry(reqs[i].Key, limit, now),
	}, false
}

// checkQuotas checks the daily and monthly rate limits of guardrails and
// routers, counted in the budget windows. Like checkRates, it only decides.
// It answers 429 with a Retry-After of when the window resets.
func (s *Server) checkQuotas(scopes []policy.Scope, now time.Time) (refusal, bool) {
	for _, sc := range scopes {
		if sc.Quota <= 0 {
			continue
		}
		if s.budgets.Spent(sc.Type, sc.ID, sc.Period, now) < sc.Quota {
			continue
		}
		resets := sc.Period.Next(now)
		unit := string(sc.Meter)
		if sc.Quota == 1 {
			unit = strings.TrimSuffix(unit, "s")
		}
		return refusal{
			status: http.StatusTooManyRequests,
			typ:    "rate_limit_error", code: string(sc.Meter) + "_quota_exceeded",
			msg: fmt.Sprintf("%s is over its limit of %d %s per %s. It resets on %s (UTC)",
				sc.Type.Possessive(), sc.Quota, unit, sc.Period,
				resets.UTC().Format("2 January 2006 at 15:04")),
			advise: true,
			retry:  resets.Sub(now),
		}, false
	}
	return refusal{}, true
}

// checkThrottles holds requests to the throttles of spent budgets. It answers
// 429, not 402: the throttle lifts by waiting, while the budget does not.
func (s *Server) checkThrottles(scopes []policy.Scope, now time.Time) (refusal, bool) {
	reqs := make([]ratelimit.Requirement, 0, len(scopes)*2)
	for _, sc := range scopes {
		reqs = append(reqs, throttleBuckets(sc)...)
	}
	i := s.limiter.Admit(reqs, now)
	if i < 0 {
		return refusal{}, true
	}
	// Each scope has two buckets, requests then tokens; see throttleBuckets.
	sc := scopes[i/2]
	limit, unit, code := sc.ThrottleRPM, "requests", "budget_throttled"
	if i%2 == 1 {
		limit, unit, code = sc.ThrottleTPM, "tokens", "budget_token_throttled"
	}
	return refusal{
		status: http.StatusTooManyRequests,
		typ:    "rate_limit_error", code: code,
		msg: fmt.Sprintf("%s has spent its %s budget, so until it resets on %s (UTC) "+
			"it is throttled to %d %s per minute",
			sc.Type.Possessive(), sc.Period.Adjective(),
			sc.Period.Next(now).UTC().Format("2 January 2006"), limit, unit),
		advise: true,
		retry:  s.limiter.Retry(reqs[i].Key, limit, now),
	}, false
}

// throttleBuckets are the request and token buckets of a spent budget's
// throttle, in that order. They are apart from the scope's own rate limit,
// and from each other's period: a day's and a month's throttle both hold.
func throttleBuckets(sc policy.Scope) []ratelimit.Requirement {
	return []ratelimit.Requirement{
		{Key: throttleKey(sc, "rpm"), PerMinute: sc.ThrottleRPM, Take: true},
		throttleTPMBucket(sc),
	}
}

// throttleTPMBucket is a spent budget's token bucket. Like tpmBucket, it is
// checked before sending and charged once the tokens are counted.
func throttleTPMBucket(sc policy.Scope) ratelimit.Requirement {
	return ratelimit.Requirement{Key: throttleKey(sc, "tpm"), PerMinute: sc.ThrottleTPM}
}

func throttleKey(sc policy.Scope, unit string) string {
	return bucketKey(sc, "throttle-"+string(sc.Period)+"-"+unit)
}

// tpmBucket is a scope's token bucket, checked before sending and charged
// once the tokens are counted.
func tpmBucket(sc policy.Scope) ratelimit.Requirement {
	return ratelimit.Requirement{Key: bucketKey(sc, "tpm"), PerMinute: sc.TPM}
}
