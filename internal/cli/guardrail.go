package cli

import (
	"context"
	"flag"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"

	"github.com/bespinian/keera-gateway/internal/control"
	"github.com/bespinian/keera-gateway/internal/policy"
)

// guardrailFlags numbers use -1 for "not given" and 0 to clear; everything
// else is cleared by its --no- flag.
type guardrailFlags struct {
	models         stringList
	noModels       bool
	locations      stringList
	noLocations    bool
	requests       int64
	tokens         int64
	per            string
	budget         float64
	period         string
	throttleReqs   int64
	throttleTokens int64
	systemPrompt   string
	noSystemPrompt bool
	filters        stringList
	noFilters      bool
	tools          stringList
	noTools        bool
}

func registerGuardrailFlags(fs *flag.FlagSet) *guardrailFlags {
	f := &guardrailFlags{}
	fs.Var(&f.models, "models", "comma-separated models this scope may use")
	fs.BoolVar(&f.noModels, "no-models", false, "stop this scope limiting the models; an outer level still does")
	fs.Var(&f.locations, "locations",
		"comma-separated places this scope's models may run, such as ch,onprem")
	fs.BoolVar(&f.noLocations, "no-locations", false,
		"stop this scope limiting where models run; an outer level still does")
	fs.Int64Var(&f.requests, "requests", -1, "requests per --per (0 clears it)")
	fs.Int64Var(&f.tokens, "tokens", -1, "tokens per --per (0 clears it)")
	fs.StringVar(&f.per, "per", "",
		"which rate limit to set, by what it counts over: minute, day or month (default: minute)")
	fs.Float64Var(&f.budget, "budget", -1, "budget per --period, in CHF (0 clears it)")
	fs.StringVar(&f.period, "period", "",
		"which budget to set, by when it resets: day or month (default: month)")
	fs.Int64Var(&f.throttleReqs, "throttle-requests", -1,
		"requests per minute still let through once the --period budget is spent (0 turns it off)")
	fs.Int64Var(&f.throttleTokens, "throttle-tokens", -1,
		"tokens per minute still let through once the --period budget is spent (0 turns it off)")
	fs.StringVar(&f.systemPrompt, "system-prompt", "",
		"standing instruction sent ahead of every chat request; @path reads a file and @- reads stdin")
	fs.BoolVar(&f.noSystemPrompt, "no-system-prompt", false, "remove this scope's system prompt")
	fs.Var(&f.filters, "filters",
		"comma-separated filters every request through this scope passes through")
	fs.BoolVar(&f.noFilters, "no-filters", false, "stop this scope applying any filter of its own")
	fs.Var(&f.tools, "tools",
		"comma-separated MCP tools this scope may call: a server, or server/tool")
	fs.BoolVar(&f.noTools, "no-tools", false, "stop this scope limiting the tools; an outer level still does")
	return f
}

// apply leaves fields alone whose flags were not given.
func (f *guardrailFlags) apply(lim *policy.Limits) error {
	setList(&lim.AllowedModels, f.models, f.noModels)
	setList(&lim.AllowedLocations, f.locations, f.noLocations)
	if err := f.applyRate(lim); err != nil {
		return err
	}
	if err := f.applyBudget(lim); err != nil {
		return err
	}
	// A --no- flag rather than a reserved word, which nobody could then use as
	// a prompt or an alias.
	switch {
	case f.noSystemPrompt:
		lim.SystemPrompt = nil
	case f.systemPrompt != "":
		text, err := textOrFile(f.systemPrompt)
		if err != nil {
			return err
		}
		lim.SystemPrompt = &text
	}
	// Clearing this scope's filters does not lift those an outer level applies.
	setList(&lim.Filters, f.filters, f.noFilters)
	setList(&lim.AllowedTools, f.tools, f.noTools)
	return nil
}

// setList treats an empty value as "not given".
func setList(dst *[]string, v stringList, none bool) {
	switch {
	case none:
		*dst = nil
	case len(v) > 0:
		// Never nil, which would read as "no limit".
		*dst = append([]string{}, v...)
	}
}

// micros rounds, because 2.01 is 2009999.99... as a float.
func micros(units float64) int64 { return int64(math.Round(units * 1_000_000)) }

// applyRate changes the --per period only. A limit left with neither count
// is removed.
func (f *guardrailFlags) applyRate(lim *policy.Limits) error {
	per := policy.PeriodMinute
	if f.per != "" {
		per = policy.Period(f.per)
		if per != policy.PeriodMinute && !per.Valid() {
			return fmt.Errorf("--per takes minute, day or month, not %q", f.per)
		}
	}
	if f.requests < 0 && f.tokens < 0 {
		if f.per != "" {
			return fmt.Errorf("--per says which rate limit to set; give --requests, --tokens or both")
		}
		return nil
	}
	i := slices.IndexFunc(lim.RateLimits, func(r policy.RateLimit) bool { return r.Per() == per })
	if i < 0 {
		lim.RateLimits = append(lim.RateLimits, policy.RateLimit{Period: per})
		i = len(lim.RateLimits) - 1
	}
	rl := &lim.RateLimits[i]
	if f.requests >= 0 {
		rl.Requests = f.requests
	}
	if f.tokens >= 0 {
		rl.Tokens = f.tokens
	}
	if rl.Requests == 0 && rl.Tokens == 0 {
		lim.RateLimits = slices.Delete(lim.RateLimits, i, i+1)
	}
	return nil
}

// applyBudget changes the --period budget only. A budget of 0 is removed,
// and a new amount keeps the throttle. A throttle left with neither count is
// removed.
func (f *guardrailFlags) applyBudget(lim *policy.Limits) error {
	period := policy.PeriodMonth
	if f.period != "" {
		period = policy.Period(f.period)
		if !period.Valid() {
			return fmt.Errorf("--period takes day or month, not %q", f.period)
		}
	}
	throttling := f.throttleReqs >= 0 || f.throttleTokens >= 0
	if f.budget < 0 && !throttling {
		if f.period != "" {
			return fmt.Errorf("--period says which budget to set; give --budget too")
		}
		return nil
	}
	isPeriod := func(b policy.Budget) bool { return b.Per() == period }
	if f.budget >= 0 && micros(f.budget) <= 0 {
		if throttling {
			return fmt.Errorf("--budget 0 removes the budget, so there is nothing to throttle")
		}
		lim.Budgets = slices.DeleteFunc(lim.Budgets, isPeriod)
		return nil
	}
	i := slices.IndexFunc(lim.Budgets, isPeriod)
	if i < 0 {
		if f.budget < 0 {
			return fmt.Errorf("there is no budget per %s to throttle; give --budget too", period)
		}
		lim.Budgets = append(lim.Budgets, policy.Budget{Period: period})
		i = len(lim.Budgets) - 1
	}
	if f.budget >= 0 {
		lim.Budgets[i].BudgetMicros = micros(f.budget)
	}
	if throttling {
		f.applyThrottle(&lim.Budgets[i])
	}
	return nil
}

func (f *guardrailFlags) applyThrottle(b *policy.Budget) {
	t := policy.Throttle{}
	if b.Throttle != nil {
		t = *b.Throttle
	}
	if f.throttleReqs >= 0 {
		t.Requests = f.throttleReqs
	}
	if f.throttleTokens >= 0 {
		t.Tokens = f.throttleTokens
	}
	b.Throttle = nil
	if t.Requests > 0 || t.Tokens > 0 {
		b.Throttle = &t
	}
}

func guardrailCmd(ctx context.Context, args []string) error {
	r := newCmdRun("guardrail", args)
	f := registerGuardrailFlags(r.fs)
	if done, err := r.parse(); done {
		return err
	}
	c := r.c
	scope, scopeID, err := scopeArgs(ctx, c, r.fs, r.org)
	if err != nil {
		return err
	}

	switch r.verb {
	case "effective":
		eff, err := effectiveFor(ctx, c, scope, scopeID)
		if err != nil {
			return err
		}
		return out(r.asJSON, eff, func(w *table) { printEffective(w, eff, nil) })
	case "set":
		lim, err := updateLimits(ctx, c, scope, scopeID, f.apply)
		if err != nil {
			return err
		}
		return out(r.asJSON, lim, func(w *table) { printLimits(w, lim) })
	default:
		return doOut(ctx, c, "GET", guardrailPath(scope, scopeID), nil, r.asJSON,
			func(w *table, lim policy.Limits) { printLimits(w, lim) })
	}
}

// scopeArgs accepts names for projects and keys. An organisation's id may be
// left out: it is then org, the caller's own, or an operator's only one.
func scopeArgs(ctx context.Context, c *client, fs *flag.FlagSet, org string) (string, string, error) {
	scope, given := fs.Arg(0), fs.Arg(1)
	switch policy.ScopeType(scope) {
	case policy.ScopeOrg:
		if given == "" {
			given = org
		}
		orgID, err := resolveOrg(ctx, c, given)
		return scope, orgID, err
	case policy.ScopeProject, policy.ScopeKey:
		if given == "" {
			return "", "", fmt.Errorf("say which %s: %s <name or id>", scope, scope)
		}
		find := projectID
		if scope == string(policy.ScopeKey) {
			find = keyID
		}
		scopeID, err := find(ctx, c, org, given)
		return scope, scopeID, err
	default:
		return "", "", fmt.Errorf("the scope is org, project or key, not %q", scope)
	}
}

// updateLimits reads before writing, so a field nobody named is kept.
func updateLimits(ctx context.Context, c *client, scope, scopeID string,
	change func(*policy.Limits) error,
) (policy.Limits, error) {
	var lim policy.Limits
	path := guardrailPath(scope, scopeID)
	if err := c.do(ctx, "GET", path, nil, &lim); err != nil {
		return lim, err
	}
	if err := change(&lim); err != nil {
		return lim, err
	}
	err := c.do(ctx, "PUT", path, lim, &lim)
	return lim, err
}

// A facet is 'guardrail set' with only some flags: 'keera limit' for the
// rates and 'keera budget' for the spend. With no flags it reports, because
// `keera limit project payments` is a question.

var facetFields = map[string][]string{"limit": {"rates"}, "budget": {"spend"}}

func facetCmd(ctx context.Context, name string, args []string) error {
	r := newCmdRun(name, args)
	f := registerGuardrailFlags(r.fs)
	// The other facet's flags are refused before parse, which says it less
	// helpfully.
	if want, ok := wantsHelp(args); ok {
		return printHelp(r.fs, name, want)
	}
	if err := wrongFacet(name, args); err != nil {
		return err
	}
	if done, err := r.parse(); done {
		return err
	}
	c := r.c
	scope, scopeID, err := scopeArgs(ctx, c, r.fs, r.org)
	if err != nil {
		return err
	}

	if changesSomething(r.fs) {
		if _, err := updateLimits(ctx, c, scope, scopeID, f.apply); err != nil {
			return err
		}
	}
	// Only this facet's part, even after a change.
	eff, err := effectiveFor(ctx, c, scope, scopeID)
	if err != nil {
		return err
	}
	return out(r.asJSON, eff, func(w *table) { printEffective(w, eff, facetFields[name]) })
}

func wrongFacet(name string, args []string) error {
	own, _ := find(name)
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		flagName, _, _ := strings.Cut(arg, "=")
		flagName = strings.TrimLeft(flagName, "-")
		if slices.Contains(own.flags, flagName) {
			continue
		}
		for _, other := range []string{"limit", "budget"} {
			c, _ := find(other)
			if other != name && slices.Contains(c.flags, flagName) {
				return fmt.Errorf("--%s is not part of 'keera %s'; it is 'keera %s --%s'",
					flagName, name, other, flagName)
			}
		}
	}
	return nil
}

// guardrailPath escapes both parts: a slash or a space would land on another
// route.
func guardrailPath(scope, scopeID string) string {
	return "/v1/guardrails/" + url.PathEscape(scope) + "/" + url.PathEscape(scopeID)
}

func effectiveFor(ctx context.Context, c *client, scope, scopeID string) (control.Effective, error) {
	var eff control.Effective
	err := c.do(ctx, "GET", guardrailPath(scope, scopeID)+"/effective", nil, &eff)
	return eff, err
}

var effectiveParts = []struct {
	name  string
	print func(*table, control.Effective)
}{
	{"models", printEffectiveModels},
	{"locations", printEffectiveLocations},
	{"rates", printEffectiveRates},
	{"spend", printEffectiveSpend},
	{"prompt", printEffectivePrompt},
	{"filters", printEffectiveFilters},
	{"tools", printEffectiveTools},
}

// printEffective names the level behind every row, so nobody changes the
// number on the wrong scope. A nil fields prints every part.
func printEffective(w *table, eff control.Effective, fields []string) {
	w.header("WHAT\tIN FORCE\tFROM")
	for _, part := range effectiveParts {
		if fields == nil || slices.Contains(fields, part.name) {
			part.print(w, eff)
		}
	}
}

func showFrom(w *table, name string, v any, from string) {
	if from == "" {
		_, _ = fmt.Fprintf(w, "%s\t%v\t\n", name, v)
		return
	}
	_, _ = fmt.Fprintf(w, "%s\t%v\tset by %s\n", name, v, from)
}

func showSet(w *table, name, unset string, set bool, v any, from string) {
	if !set {
		v, from = unset, ""
	}
	showFrom(w, name, v, from)
}

func printEffectiveModels(w *table, eff control.Effective) {
	showSet(w, "models", "(every enabled model)", eff.AllowedModels != nil,
		strings.Join(eff.AllowedModels, ","),
		narrowedBy(eff, func(l policy.Limits) bool { return l.AllowedModels != nil }))
}

func printEffectiveLocations(w *table, eff control.Effective) {
	showSet(w, "locations", "(anywhere)", eff.AllowedLocations != nil,
		strings.Join(eff.AllowedLocations, ","),
		narrowedBy(eff, func(l policy.Limits) bool { return l.AllowedLocations != nil }))
}

// Rate limits and budgets do not merge, since every one must hold, so each is
// printed with its level.
func printEffectiveRates(w *table, eff control.Effective) {
	printEveryLevel(w, eff, "rate limit", ratesOf)
}

func printEffectiveSpend(w *table, eff control.Effective) {
	printEveryLevel(w, eff, "budget", budgetsOf)
}

func printEveryLevel(w *table, eff control.Effective, name string, says func(policy.Limits) []string) {
	limited := false
	for _, l := range eff.Levels {
		for _, v := range says(l.Limits) {
			limited = true
			showFrom(w, name, v, levelLabel(l))
		}
	}
	if !limited {
		showFrom(w, name, "(unlimited)", "")
	}
}

func ratesOf(lim policy.Limits) []string {
	var out []string
	for _, rl := range lim.RateLimits {
		if rl.Requests > 0 || rl.Tokens > 0 {
			out = append(out, rateText(rl))
		}
	}
	return out
}

func rateText(rl policy.RateLimit) string {
	var parts []string
	if rl.Requests > 0 {
		parts = append(parts, fmt.Sprintf("%d requests", rl.Requests))
	}
	if rl.Tokens > 0 {
		parts = append(parts, fmt.Sprintf("%d tokens", rl.Tokens))
	}
	return strings.Join(parts, " and ") + " per " + string(rl.Per())
}

func budgetText(b policy.Budget) string {
	text := policy.FormatMoney(b.BudgetMicros) + " per " + string(b.Per())
	if t := b.Throttle; t != nil {
		text += ", then " + rateText(policy.RateLimit{Requests: t.Requests, Tokens: t.Tokens})
	}
	return text
}

func budgetsOf(lim policy.Limits) []string {
	var out []string
	for _, b := range lim.Budgets {
		out = append(out, budgetText(b))
	}
	return out
}

func printEffectivePrompt(w *table, eff control.Effective) {
	showSet(w, "system prompt", "(none)", eff.SystemPrompt != "",
		firstLine(eff.SystemPrompt),
		joinedFrom(eff, func(l policy.Limits) bool { return l.SystemPrompt != nil }))
}

func printEffectiveFilters(w *table, eff control.Effective) {
	showSet(w, "filters", "(none)", len(eff.Filters) > 0,
		strings.Join(eff.Filters, ","),
		joinedFrom(eff, func(l policy.Limits) bool { return len(l.Filters) > 0 }))
}

func printEffectiveTools(w *table, eff control.Effective) {
	showSet(w, "mcp tools", "(every tool of every MCP server)", eff.AllowedTools != nil,
		joinedOr(eff.AllowedTools, "(none)"),
		narrowedBy(eff, func(l policy.Limits) bool { return l.AllowedTools != nil }))
}

// narrowedBy names the innermost level that set a field, which decided it.
func narrowedBy(eff control.Effective, set func(policy.Limits) bool) string {
	from := ""
	for _, l := range eff.Levels {
		if set(l.Limits) {
			from = levelLabel(l)
		}
	}
	return from
}

// joinedFrom is for fields that add up rather than narrow.
func joinedFrom(eff control.Effective, set func(policy.Limits) bool) string {
	var names []string
	for _, l := range eff.Levels {
		if set(l.Limits) {
			names = append(names, levelLabel(l))
		}
	}
	return strings.Join(names, " then ")
}

func levelLabel(l control.EffectiveLevel) string {
	if l.Name == "" {
		return string(l.Type) + " " + l.ID
	}
	return string(l.Type) + " " + l.Name
}

func showEach(w *table, name string, vs []string) {
	if len(vs) == 0 {
		vs = []string{notSet}
	}
	for _, v := range vs {
		show(w, name, v)
	}
}

// notSet is not "unlimited", because an outer level may still set the field.
const notSet = "(not set here)"

// printLimits shows one scope's own guardrail; 'guardrail effective' shows
// what applies.
func printLimits(w *table, lim policy.Limits) {
	show(w, "models", joinedOr(lim.AllowedModels, notSet))
	show(w, "locations", joinedOr(lim.AllowedLocations, notSet))
	showEach(w, "rate limit", ratesOf(lim))
	showEach(w, "budget", budgetsOf(lim))
	if len(lim.Filters) == 0 {
		show(w, "filters", "(none)")
	} else {
		show(w, "filters", strings.Join(lim.Filters, ","))
	}
	show(w, "mcp tools", joinedOr(lim.AllowedTools, notSet))
	if lim.SystemPrompt == nil {
		show(w, "system prompt", "(none)")
	} else {
		// --json has the whole text.
		show(w, "system prompt", firstLine(*lim.SystemPrompt))
	}
}

func joinedOr(items []string, none string) string {
	if items == nil {
		return none
	}
	return strings.Join(items, ",")
}
