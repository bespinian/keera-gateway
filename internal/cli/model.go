package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/bespinian/keera-gateway/internal/catalog"
	"github.com/bespinian/keera-gateway/internal/gateway"
	"github.com/bespinian/keera-gateway/internal/policy"
)

const disabledUsage = "add the model without serving it yet"

// modelFlags are a catalogue entry's fields. A flag left out keeps its value,
// so `keera model set` can change one field.
type modelFlags struct {
	provider     string
	backends     stringList
	productID    string
	backendModel string
	kind         string
	displayName  string
	description  string
	// named, describe and capable record whether --display-name,
	// --description and --capabilities were given, so an empty one clears.
	named          bool
	describe       bool
	capable        bool
	capabilityList stringList
	maxContext     int
	maxInFlight    int
	releaseDate    string
	location       string
	priceIn        float64
	priceOut       float64
	priceCached    float64
	priceWrite     float64
	priceAudio     float64
	apiKey         string
	noAPIKey       bool
	subscription   bool
	noSubscription bool
	disabled       bool
}

func registerModelFlags(fs *flag.FlagSet) *modelFlags {
	f := &modelFlags{}
	fs.StringVar(&f.provider, "provider", "",
		"hosted provider filling in the endpoint, context window, prices, display name, "+
			"description, release date and location")
	fs.Var(&f.backends, "backend", "an OpenAI-compatible base URL; repeat it for several")
	fs.StringVar(&f.productID, "product-id", "",
		"for a provider that serves each customer at their own address, the id its endpoint "+
			"carries - for infomaniak, your AI Service's product id")
	fs.StringVar(&f.backendModel, "backend-model", "",
		"the model name the backend serves, which for vLLM is --served-model-name")
	fs.StringVar(&f.kind, "kind", "",
		"chat, completion, embedding, rerank, transcription or decision (default: chat)")
	fs.StringVar(&f.displayName, "display-name", "",
		"the model's name for people, such as \"Claude Haiku 5.5\" "+
			"(a --provider model starts with that provider's own)")
	fs.StringVar(&f.description, "description", "",
		"what the model is for, in a sentence; clients see it and routers decide on it "+
			"(a --provider model starts with that provider's own)")
	fs.IntVar(&f.maxContext, "max-context-tokens", -1, "context window: advertised to clients, and a request that cannot fit is refused")
	fs.IntVar(&f.maxInFlight, "max-in-flight", -1,
		"the most requests the model works on at once, per gateway replica; one over it "+
			"goes to a route step's next destination or is refused (0: no cap)")
	fs.StringVar(&f.releaseDate, "release-date", "",
		"the day the model came out, as YYYY-MM-DD (a --provider model starts with that provider's own)")
	fs.Var(&f.capabilityList, "capabilities",
		"what a chat model can do beyond text, comma-separated: tools, for one that calls "+
			"tools, vision, for one that reads images, and reasoning, for one that takes a "+
			"reasoning effort (a --provider model starts with "+
			"that provider's own)")
	fs.StringVar(&f.location, "location", "",
		"where the model runs, such as ch, usa or onprem (default: the provider's; "+
			"without one, onprem for a backend inside your network)")
	fs.Float64Var(&f.priceIn, "price-in", -1,
		"input price per million tokens, in CHF, of a --provider model (a self-hosted one "+
			"costs the deployment's gateway fee)")
	fs.Float64Var(&f.priceOut, "price-out", -1, "output price per million tokens")
	fs.Float64Var(&f.priceCached, "price-cached", -1,
		"price per million input tokens the provider served from its own prompt cache "+
			"(default: the --provider's rate, else the input price)")
	fs.Float64Var(&f.priceWrite, "price-cache-write", -1,
		"price per million input tokens the provider wrote to its own prompt cache "+
			"(default: the --provider's rate, else the input price)")
	fs.Float64Var(&f.priceAudio, "price-audio", -1,
		"price per minute of audio, in CHF, of a --provider transcription model sold by the minute")
	fs.StringVar(&f.apiKey, "api-key", "",
		"the provider key the gateway sends to the backend, stored encrypted; @path reads "+
			"a file and @- reads stdin")
	fs.BoolVar(&f.noAPIKey, "no-api-key", false, "remove the stored provider key")
	fs.BoolVar(&f.subscription, "subscription", false,
		"each caller's own Claude subscription pays; needs --provider anthropic, and takes no "+
			"API key (see https://docs.keera.ch/operate/claude-plans/)")
	fs.BoolVar(&f.noSubscription, "no-subscription", false,
		"the organisation pays again; give --api-key too, unless the deployment holds "+
			"the provider's key")
	return f
}

func applyModelFlags(m catalog.Model, f *modelFlags) catalog.Model {
	if f.provider != "" {
		// A new provider brings its own address and model values, unless the
		// flags set them too.
		if !strings.EqualFold(f.provider, m.Provider) {
			m.Location = ""
			m.Backends = nil
			m = clearModelValues(m)
		}
		m.Provider = f.provider
	}
	if len(f.backends) > 0 {
		m.Backends = f.backends
	}
	if f.productID != "" {
		m.ProductID = f.productID
		// The stored addresses contain the old id, so they are rebuilt unless
		// --backend is given.
		if len(f.backends) == 0 {
			m.Backends = nil
		}
	}
	if f.backendModel != "" {
		// Another model has its own values, which a provider fills in again.
		// Without a provider only the name and date go: nothing would refill
		// the prices, and a model with none is billed at nothing.
		if f.backendModel != m.BackendModel {
			m.DisplayName = ""
			m.ReleaseDate = ""
			if m.Provider != "" {
				// A location the table gave goes too, as the next model may run
				// elsewhere. One somebody set stays.
				if p, ok := catalog.ProviderByName(m.Provider); ok &&
					m.Location == p.LocationOf(m.BackendModel) {
					m.Location = ""
				}
				m = clearModelValues(m)
			}
		}
		m.BackendModel = f.backendModel
	}
	if f.kind != "" {
		m.Kind = f.kind
	}
	if f.named {
		m.DisplayName = f.displayName
	}
	if f.describe {
		m.Description = f.description
	}
	if f.maxContext >= 0 {
		n := f.maxContext
		m.MaxContext = &n
	}
	if f.maxInFlight >= 0 {
		m.MaxInFlight = f.maxInFlight
	}
	if f.releaseDate != "" {
		m.ReleaseDate = f.releaseDate
	}
	if f.capable {
		m.Capabilities = []policy.Capability{}
		for _, c := range f.capabilityList {
			m.Capabilities = append(m.Capabilities, policy.Capability(c))
		}
	}
	if f.location != "" {
		m.Location = f.location
	}
	setPrice(&m.InputMicrosPerMTok, f.priceIn)
	setPrice(&m.OutputMicrosPerMTok, f.priceOut)
	setPrice(&m.CachedInputMicrosPerMTok, f.priceCached)
	setPrice(&m.CacheWriteMicrosPerMTok, f.priceWrite)
	setPrice(&m.AudioMicrosPerMinute, f.priceAudio)
	if f.subscription {
		m.Subscription = true
	}
	if f.noSubscription {
		m.Subscription = false
	}
	if f.disabled {
		m.Disabled = true
	}
	return m
}

// clearModelValues empties what a provider's table fills in, so it is filled
// in again for another model.
func clearModelValues(m catalog.Model) catalog.Model {
	m.DisplayName = ""
	m.Description = ""
	m.ReleaseDate = ""
	m.InputMicrosPerMTok = nil
	m.OutputMicrosPerMTok = nil
	m.CachedInputMicrosPerMTok = nil
	m.CacheWriteMicrosPerMTok = nil
	m.LongPrompt = nil
	m.AudioMicrosPerMinute = nil
	m.Capabilities = nil
	m.MaxContext = nil
	return m
}

// setPrice takes CHF per million tokens, or per minute of audio; -1 means
// "not given".
func setPrice(dst **int64, units float64) {
	if units >= 0 {
		m := micros(units)
		*dst = &m
	}
}

// credential returns nil to keep the stored key, "" to remove it, or the
// secret.
func credential(apiKey string, noAPIKey bool) (*string, error) {
	switch {
	case noAPIKey:
		empty := ""
		return &empty, nil
	case apiKey != "":
		text, err := textOrFile(apiKey)
		if err != nil {
			return nil, err
		}
		if text == "" {
			return nil, fmt.Errorf("--api-key was given but is empty; use --no-api-key to remove one")
		}
		return &text, nil
	}
	return nil, nil
}

// declared turns a stored model back into template-file form, so `set` goes
// through the same validation as `add` and a file.
func declared(m policy.Model) catalog.Model {
	in, outPrice, maxContext := m.InputMicrosPerMTok, m.OutputMicrosPerMTok, m.MaxContext
	cachedPrice, writePrice := m.CachedInputMicrosPerMTok, m.CacheWriteMicrosPerMTok
	audioPrice := m.AudioMicrosPerMinute
	return catalog.Model{
		Alias:        m.Alias,
		Kind:         string(m.Kind),
		Backends:     m.Backends,
		BackendModel: m.BackendModel,
		// Kept so `set` does not drop it. Expanding it again changes nothing.
		Provider:                 m.Provider,
		DisplayName:              m.DisplayName,
		Description:              m.Description,
		InputMicrosPerMTok:       &in,
		OutputMicrosPerMTok:      &outPrice,
		CachedInputMicrosPerMTok: &cachedPrice,
		CacheWriteMicrosPerMTok:  &writePrice,
		LongPrompt:               m.LongPrompt,
		AudioMicrosPerMinute:     &audioPrice,
		// Never nil, so the provider's do not come back over a cleared list.
		Capabilities: append([]policy.Capability{}, m.Capabilities...),
		MaxContext:   &maxContext,
		MaxInFlight:  m.MaxInFlight,
		ReleaseDate:  m.ReleaseDate,
		Location:     m.Location,
		Subscription: m.Subscription,
		Disabled:     !m.Enabled,
	}
}

// modelPut leaves the credential out unless it was set, so a save never wipes
// a key nobody mentioned.
type modelPut struct {
	policy.Model
	APIKey *string `json:"api_key,omitempty"`
}

type modelRun struct {
	*aliasRun
	f *modelFlags
}

func modelCmd(ctx context.Context, args []string) error {
	r := &modelRun{aliasRun: newAliasRun("model", "models", "model", args)}
	r.f = registerModelFlags(r.fs)
	r.fs.BoolVar(&r.f.disabled, "disabled", false, disabledUsage)
	r.reword("set", "display-name", "the model's name for people; an empty one clears it, "+
		"or goes back to the provider's")
	r.reword("set", "description", "what the model is for, in a sentence; an empty one clears it")
	r.reword("set", "kind", "chat, completion, embedding, rerank, transcription or decision")
	r.reword("set", "release-date", "the day the model came out, as YYYY-MM-DD")
	r.reword("set", "location", "where the model runs, such as ch, usa or onprem")
	if done, err := r.parse(); done {
		return err
	}
	r.f.named = given(r.fs, "display-name")
	r.f.describe = given(r.fs, "description")
	r.f.capable = given(r.fs, "capabilities")

	// No organisation needed. validate needs no server either, so CI can run
	// it.
	switch r.verb {
	case "validate":
		return r.validate()
	case "catalogue":
		return r.catalogue(ctx)
	}

	// apply reads the file first, so a bad file fails without a call.
	if r.verb != "apply" {
		if err := r.resolveOrg(ctx); err != nil {
			return err
		}
	}
	switch r.verb {
	case "add", "set":
		return r.put(ctx)
	case "enable", "disable":
		return r.toggle(ctx)
	case "check":
		return r.check(ctx)
	case "apply":
		return r.apply(ctx)
	case "delete":
		return r.delete(ctx)
	default:
		return listAliases(ctx, r.aliasRun, printModels)
	}
}

// loadModels reads a template file, or stdin for -, as router --file does.
func loadModels(path string) ([]policy.Model, error) {
	if path != "-" {
		return catalog.LoadModels(path)
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, fmt.Errorf("reading stdin: %w", err)
	}
	models, err := catalog.ParseModels(raw)
	if err != nil {
		return nil, fmt.Errorf("stdin: %w", err)
	}
	return models, nil
}

func (r *modelRun) validate() error {
	models, err := loadModels(r.fs.Arg(0))
	if err != nil {
		return err
	}
	return out(r.asJSON, models, func(w *table) { printModels(w, models) })
}

type providerEntry struct {
	catalog.Provider
	PlatformKey bool `json:"platform_key,omitempty"`
}

// catalogue asks the gateway, as the panel does, which also says which keys
// it holds. Without a sign-in it shows the list built into this binary.
func (r *modelRun) catalogue(ctx context.Context) error {
	var providers []providerEntry
	if r.c.bearer() == "" {
		for _, p := range catalog.Providers() {
			providers = append(providers, providerEntry{Provider: p})
		}
		fmt.Fprintln(os.Stderr, styleErr.warn("Not signed in, so this is the catalogue "+
			"built into this keera, not the one a deployment uses."))
	} else {
		var err error
		if providers, err = list[providerEntry](ctx, r.c, "/v1/providers"); err != nil {
			return err
		}
	}
	return out(r.asJSON, providers, func(w *table) { printProviders(w, providers) })
}

func modelAlias(m policy.Model) string { return m.Alias }

// put is 'add' and 'set'. The endpoint replaces the entry, so 'set' starts
// from the stored one.
func (r *modelRun) put(ctx context.Context) error {
	alias := r.fs.Arg(0)
	current, err := startPut(ctx, r.aliasRun, alias, policy.Model{}, modelAlias)
	if err != nil {
		return err
	}
	if r.verb == "add" {
		return r.save(ctx, alias, catalog.Model{Alias: alias})
	}
	return r.save(ctx, alias, declared(current))
}

func (r *modelRun) save(ctx context.Context, alias string, m catalog.Model) error {
	parsed, err := catalog.ParseModel(applyModelFlags(m, r.f))
	if err != nil {
		return fmt.Errorf("%s: %w", alias, err)
	}
	parsed.OrgID = r.orgID
	if parsed.SelfHosted() && r.f.pricesGiven() {
		return errors.New("a self-hosted model costs this deployment's gateway fee, so its " +
			"prices cannot be set; --price-in, --price-out, --price-cached, " +
			"--price-cache-write and --price-audio are for a --provider model. See " +
			"https://docs.keera.ch/manage/billing/")
	}
	cred, err := credential(r.f.apiKey, r.f.noAPIKey)
	if err != nil {
		return err
	}
	return r.putModel(ctx, parsed, cred)
}

func (r *modelRun) toggle(ctx context.Context) error {
	m, err := r.find(ctx, r.fs.Arg(0))
	if err != nil {
		return err
	}
	m.Enabled = r.verb == "enable"
	return r.putModel(ctx, m, nil)
}

func (r *modelRun) check(ctx context.Context) error {
	alias := r.fs.Arg(0)
	m, err := r.find(ctx, alias)
	if err != nil {
		return err
	}
	chat := m.Kind == policy.KindChat || m.Kind == ""
	return checkProbe(ctx, r.c, r.path(alias, "/check"), "the model "+alias, r.asJSON,
		func(w *table, p gateway.Probe) { printProbe(w, p, chat) },
		func(p gateway.Probe) bool { return p.OK })
}

func (r *modelRun) apply(ctx context.Context) error {
	models, err := loadModels(r.fs.Arg(0))
	if err != nil {
		return err
	}
	if err := r.resolveOrg(ctx); err != nil {
		return err
	}
	// One at a time, as the endpoint takes them. The file was validated, so a
	// re-run after a stop halfway is safe.
	for i, m := range models {
		m.OrgID = r.orgID
		if err := r.c.do(ctx, "PUT", r.path(m.Alias, ""), modelPut{Model: m}, &models[i]); err != nil {
			return fmt.Errorf("applying %s: %w", m.Alias, err)
		}
	}
	return out(r.asJSON, models, func(w *table) {
		printModels(w, models)
		_, _ = fmt.Fprintf(w, "\napplied %s. A model the file does not name is left alone.\n",
			plural(len(models), "model"))
	})
}

func (r *modelRun) delete(ctx context.Context) error {
	m, err := r.find(ctx, r.fs.Arg(0))
	if err != nil {
		return err
	}
	var lines []string
	if !r.yes {
		filters, routers, err := modelUsers(ctx, r.c, m.OrgID, m.Alias)
		if err != nil {
			return err
		}
		lines = modelDeleteLines(m, filters, routers)
	}
	return r.deleteEntry(ctx, m.Alias, lines)
}

// catalogue leaves the organisation to the control plane when orgID is empty.
func catalogue(ctx context.Context, c *client, orgID string) ([]policy.Model, error) {
	return list[policy.Model](ctx, c, inOrg("/v1/models", orgID))
}

func findModel(models []policy.Model, alias string) (policy.Model, bool) {
	for _, m := range models {
		if m.Alias == alias {
			return m, true
		}
	}
	return policy.Model{}, false
}

func (r *modelRun) find(ctx context.Context, alias string) (policy.Model, error) {
	return findAlias(ctx, r.aliasRun, alias, modelAlias)
}

func (r *modelRun) putModel(ctx context.Context, m policy.Model, cred *string) error {
	var saved policy.Model
	if err := r.c.do(ctx, "PUT", r.path(m.Alias, ""), modelPut{Model: m, APIKey: cred}, &saved); err != nil {
		return err
	}
	err := out(r.asJSON, saved, func(w *table) { printModel(w, saved) })
	warnUnusedBackends(r.f.backends, saved)
	return err
}

// pricesGiven says a --price-* flag was given.
func (f *modelFlags) pricesGiven() bool {
	return f.priceIn >= 0 || f.priceOut >= 0 || f.priceCached >= 0 || f.priceWrite >= 0 ||
		f.priceAudio >= 0
}

// warnUnusedBackends says when the gateway ignored --backend, as it does for a
// model on the deployment's own key. It writes to stderr.
func warnUnusedBackends(asked []string, saved policy.Model) {
	if len(asked) == 0 || !saved.PlatformKey || slices.Equal(asked, saved.Backends) {
		return
	}
	fmt.Fprintf(os.Stderr, "\nThis deployment holds the %s key, which goes only to %s,\n"+
		"so --backend was not used.\n", saved.Provider, strings.Join(saved.Backends, ", "))
}

// modelUsers lists the filters and routers that name a model, which block its
// deletion.
func modelUsers(ctx context.Context, c *client, orgID, alias string) (filters, routers []string, err error) {
	fs, err := list[policy.Filter](ctx, c, inOrg("/v1/filters", orgID))
	if err != nil {
		return nil, nil, err
	}
	for _, f := range fs {
		if f.Model == alias {
			filters = append(filters, f.Alias)
		}
	}
	rs, err := list[policy.Router](ctx, c, inOrg("/v1/routers", orgID))
	if err != nil {
		return nil, nil, err
	}
	for _, rt := range rs {
		if rt.Uses(policy.StepModel, alias) {
			routers = append(routers, rt.Alias)
		}
	}
	return filters, routers, nil
}

func modelDeleteLines(m policy.Model, filters, routers []string) []string {
	lines := []string{
		"  every client that names it starts being refused",
		"  guardrails that allow only " + m.Alias + " stop allowing anything",
	}
	var users []string
	for _, f := range filters {
		users = append(users, "filter "+f)
	}
	for _, rt := range routers {
		users = append(users, "router "+rt)
	}
	if len(users) > 0 {
		// The control plane refuses it; this says why first.
		lines = append(lines, "  nothing yet: it is refused while these use it: "+
			strings.Join(users, ", "))
	}
	if m.HasAPIKey {
		lines = append(lines, "  its stored credential is removed")
	}
	return append(lines, "Usage history and the audit log are kept.")
}

func printProviders(w *table, providers []providerEntry) {
	for i, p := range providers {
		if i > 0 {
			_, _ = fmt.Fprintln(w)
		}
		// Only someone who can add a model is told where a provider is.
		if p.Endpoint != "" {
			_, _ = fmt.Fprintf(w, "%s - %s\n", p.Name, p.Endpoint)
		} else {
			_, _ = fmt.Fprintln(w, p.Name)
		}
		if p.Summary != "" {
			_, _ = fmt.Fprintf(w, "  %s\n", p.Summary)
		}
		places := p.Locations()
		_, _ = fmt.Fprintf(w, "  runs in %s, serves %s\n", strings.Join(places, ", "),
			kindNames(p.Kinds))
		if p.PlatformKey {
			_, _ = fmt.Fprintf(w, "  this deployment holds its key, so a model here takes none\n")
		}
		if p.NeedsProductID {
			_, _ = fmt.Fprintf(w, "  its address is per customer, so a model "+
				"here also needs --product-id\n")
		}
		// A location column only where the models run in more than one place.
		// The description goes last, since a trailing cell is not padded.
		where, at := "", func(string) string { return "" }
		if len(places) > 1 {
			where = "LOCATION\t"
			at = func(id string) string { return p.LocationOf(id) + "\t" }
		}
		w.header(fmt.Sprintf(
			"  MODEL\tNAME\t%sRELEASED\tCONTEXT\tIN/MTOK\tCACHED/MTOK\tWRITE/MTOK\t"+
				"OUT/MTOK (%s)\tDESCRIPTION", where, policy.Currency))
		for _, m := range p.Models {
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%s%s\t%d\t%s\t%s\t%s\t%s\t%s\n", m.ID,
				dash(m.DisplayName), at(m.ID), dash(m.ReleaseDate),
				m.MaxContext,
				policy.FormatMicros(m.InputMicrosPerMTok),
				optionalPrice(m.CachedInputMicrosPerMTok),
				optionalPrice(m.CacheWriteMicrosPerMTok),
				policy.FormatMicros(m.OutputMicrosPerMTok), m.Description)
		}
		for _, m := range p.Models {
			if m.LongPrompt != nil {
				_, _ = fmt.Fprintf(w, "  %s: %s\n", noteLabel(p.Provider, m), longPromptPrices(*m.LongPrompt))
			}
			if m.AudioMicrosPerMinute > 0 {
				_, _ = fmt.Fprintf(w, "  %s: %s per minute of audio\n", noteLabel(p.Provider, m),
					policy.FormatPrice(m.AudioMicrosPerMinute))
			}
		}
	}
}

// noteLabel names a provider's model in a note under the table: by its id,
// and by its kind too where the provider serves the id on several APIs.
func noteLabel(p catalog.Provider, m catalog.ProviderModel) string {
	n := 0
	for _, other := range p.Models {
		if other.ID == m.ID {
			n++
		}
	}
	if n < 2 {
		return m.ID
	}
	return fmt.Sprintf("%s (%s)", m.ID, cmp.Or(m.Kind, policy.KindChat))
}

func printModels(w *table, models []policy.Model) {
	w.header(fmt.Sprintf("ALIAS\tNAME\tKIND\tBACKEND MODEL\tPROVIDER\tLOCATION\tRELEASED\t"+
		"IN/MTOK\tCACHED/MTOK\tOUT/MTOK (%s)\tSTATUS", policy.Currency))
	for _, m := range models {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			m.Alias, dash(m.DisplayName), m.Kind, m.BackendModel, dash(m.Provider), dash(m.Location),
			dash(m.ReleaseDate),
			policy.FormatMicros(m.InputMicrosPerMTok), optionalPrice(m.CachedInputMicrosPerMTok),
			policy.FormatMicros(m.OutputMicrosPerMTok), enabledStatus(m.Enabled))
	}
}

func enabledStatus(enabled bool) string {
	if enabled {
		return statusWord("enabled")
	}
	return statusWord("disabled")
}

// optionalPrice shows a dash rather than 0.00 for no rate, because those
// tokens are charged at the input price, not free.
func optionalPrice(micros int64) string {
	if micros == 0 {
		return "-"
	}
	return policy.FormatMicros(micros)
}

func longPromptPrices(t policy.PriceTier) string {
	return fmt.Sprintf("over %d tokens (%s): %s in, %s cached, %s written, %s out",
		t.AboveTokens, policy.Currency, policy.FormatMicros(t.InputMicrosPerMTok),
		optionalPrice(t.CachedInputMicrosPerMTok), optionalPrice(t.CacheWriteMicrosPerMTok),
		policy.FormatMicros(t.OutputMicrosPerMTok))
}

func printModel(w *table, m policy.Model) {
	show(w, "alias", m.Alias)
	show(w, "kind", m.Kind)
	show(w, "backend model", m.BackendModel)
	showIfSet(w, "display name", m.DisplayName)
	show(w, "backends", strings.Join(m.Backends, ", "))
	showIfSet(w, "provider", m.Provider)
	show(w, "location", dash(m.Location))
	showIfSet(w, "released", m.ReleaseDate)
	if m.Kind == policy.KindChat {
		show(w, "capabilities", capabilityWords(m.Capabilities))
	}
	// Printed even when missing: without one a router knows the model by its
	// alias alone.
	if m.Description != "" {
		show(w, "description", m.Description)
	} else {
		show(w, "description", "(none - a router choosing this model is told only its alias)")
	}
	if m.MaxContext > 0 {
		show(w, "max context", m.MaxContext)
	} else {
		show(w, "max context", "(not advertised)")
	}
	if m.MaxInFlight > 0 {
		show(w, "max in flight", fmt.Sprintf("%d per replica", m.MaxInFlight))
	}
	show(w, "in/mtok", policy.FormatPrice(m.InputMicrosPerMTok))
	show(w, "out/mtok", policy.FormatPrice(m.OutputMicrosPerMTok))
	if m.AudioMicrosPerMinute > 0 {
		show(w, "audio/minute", policy.FormatPrice(m.AudioMicrosPerMinute))
	}
	// In words rather than 0.00: an unstated rate is not free.
	if m.CachedInputMicrosPerMTok > 0 {
		show(w, "cached in/mtok", policy.FormatPrice(m.CachedInputMicrosPerMTok))
	} else {
		show(w, "cached in/mtok", "(not stated - charged at the input price)")
	}
	if m.CacheWriteMicrosPerMTok > 0 {
		show(w, "cache write/mtok", policy.FormatPrice(m.CacheWriteMicrosPerMTok))
	} else {
		show(w, "cache write/mtok", "(not stated - charged at the input price)")
	}
	if m.LongPrompt != nil {
		show(w, "long prompts", longPromptPrices(*m.LongPrompt))
	}
	show(w, "credential", credentialSource(m))
	if m.Subscription {
		show(w, "paid by", "each caller's own Claude subscription; the prices only say "+
			"what the API would have charged")
	}
	show(w, "enabled", yesNo(m.Enabled))
}

// capabilityWords lists a model's capabilities, or says it has none.
func capabilityWords(cs []policy.Capability) string {
	if len(cs) == 0 {
		return "(none - text only, no tools or images)"
	}
	return policy.JoinCapabilities(cs, ",")
}

// credentialSource helps an operator debugging a 401.
func credentialSource(m policy.Model) string {
	switch {
	case m.Subscription:
		return "caller's Claude sign-in"
	case m.PlatformKey:
		return "the deployment's " + m.Provider + " key, billed"
	case m.HasAPIKey:
		return "stored"
	}
	return "-"
}

// printProbe leaves out streaming and tool calls for a model that is not chat.
func printProbe(w *table, p gateway.Probe, chat bool) {
	show(w, "alias", p.Alias)
	showIfSet(w, "backend", p.Backend)
	if p.Reachable {
		show(w, "reachable", fmt.Sprintf("%s (HTTP %d)", yesNo(true), p.Status))
	} else {
		show(w, "reachable", yesNo(false))
	}
	if chat {
		show(w, "streamed", yesNo(p.Streamed))
		switch {
		case p.ToolCallAsText:
			show(w, "tool calls", "returned as text - the backend's tool parser does not match this model")
		case p.ToolsOff:
			show(w, "tool calls", "turned off on the backend")
		default:
			show(w, "tool calls", yesNo(p.ToolCalls))
		}
	}
	showIfSet(w, "served model", p.Served)
	if p.TTFTMillis > 0 {
		show(w, "first token", fmt.Sprintf("%dms", p.TTFTMillis))
	}
	if p.TotalMS > 0 {
		show(w, "total", fmt.Sprintf("%dms", p.TotalMS))
	}
	for _, warning := range p.Warnings {
		show(w, "warning", warning)
	}
	showIfSet(w, "error", p.Error)
	if !p.OK && p.Sample != "" {
		show(w, "sample", firstLine(p.Sample))
	}
	show(w, "result", yesNo(p.OK))
}

func kindNames(kinds []policy.Kind) string {
	names := make([]string, 0, len(kinds))
	for _, k := range kinds {
		names = append(names, string(k))
	}
	return strings.Join(names, ", ")
}
