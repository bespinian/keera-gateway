package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// customProviderFlags are a custom provider's fields. A flag left out keeps
// its value, so `keera custom-provider set` can change one field.
type customProviderFlags struct {
	backend     string
	displayName string
	kind        string
	location    string
	apiKey      string
	noAPIKey    bool
	discover    bool
	noDiscover  bool
}

type customProviderPut struct {
	DisplayName string  `json:"display_name"`
	Backend     string  `json:"backend"`
	Kind        string  `json:"kind"`
	Location    string  `json:"location"`
	Discover    bool    `json:"discover"`
	APIKey      *string `json:"api_key,omitempty"`
}

func customProviderCmd(ctx context.Context, args []string) error {
	c := &customProviderRun{
		aliasRun: newAliasRun("custom-provider", "custom-providers", "custom provider", args),
	}
	c.addHint = "keera custom-provider add <name> --backend <url>"
	f := &customProviderFlags{}
	c.fs.StringVar(&f.backend, "backend", "",
		"the OpenAI-compatible base URL its models are sent to")
	c.fs.StringVar(&f.displayName, "display-name", "", "the name people see, such as Homelab")
	c.fs.StringVar(&f.kind, "kind", "",
		"kind of a discovered model whose entry lists no endpoints: chat, completion, embedding, "+
			"rerank, transcription or decision (default chat)")
	c.fs.StringVar(&f.location, "location", "", "where its models run, such as ch or onprem")
	c.fs.StringVar(&f.apiKey, "api-key", "",
		"the backend's key, stored encrypted and given to each of its models; @path reads a file "+
			"and @- reads stdin")
	c.fs.BoolVar(&f.noAPIKey, "no-api-key", false, "remove the stored key")
	c.fs.BoolVar(&f.discover, "discover", false,
		"keep a model for each one the backend lists on <url>/models")
	c.fs.BoolVar(&f.noDiscover, "no-discover", false, "stop reading the list, leaving its models as they are")
	c.f = f
	c.reword("add", "backend", "the OpenAI-compatible base URL its models are sent to (required)")
	if done, err := c.parse(); done {
		return err
	}
	if err := c.resolveOrg(ctx); err != nil {
		return err
	}
	switch c.verb {
	case "add", "set":
		return c.save(ctx)
	case "read":
		return doOut(ctx, c.c, "POST", c.path(c.fs.Arg(0), "/read"), nil, c.asJSON, printCustomProvider)
	case "delete":
		return c.delete(ctx)
	default:
		return listAliases(ctx, c.aliasRun, printCustomProviders)
	}
}

type customProviderRun struct {
	*aliasRun
	f *customProviderFlags
}

func customProviderName(c policy.CustomProvider) string { return c.Name }

// save is 'add' and 'set'. 'set' reads the provider first, so a flag left out
// keeps its value.
func (c *customProviderRun) save(ctx context.Context) error {
	f, name := c.f, c.fs.Arg(0)
	cur, err := startPut(ctx, c.aliasRun, name, policy.CustomProvider{}, customProviderName)
	if err != nil {
		return err
	}
	put := customProviderPut{
		DisplayName: cur.DisplayName, Backend: cur.Backend, Kind: string(cur.Kind),
		Location: cur.Location, Discover: cur.Discover,
	}
	c.fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "backend":
			put.Backend = f.backend
		case "display-name":
			put.DisplayName = f.displayName
		case "kind":
			put.Kind = f.kind
		case "location":
			put.Location = f.location
		case "discover":
			put.Discover = f.discover
		case "no-discover":
			put.Discover = !f.noDiscover
		}
	})
	if c.verb == "add" && put.Backend == "" {
		return fmt.Errorf("--backend is required: the OpenAI-compatible base URL its models are sent to")
	}
	cred, err := credential(f.apiKey, f.noAPIKey)
	if err != nil {
		return err
	}
	put.APIKey = cred
	return putAlias(ctx, c.aliasRun, name, put, printCustomProvider)
}

func (c *customProviderRun) delete(ctx context.Context) error {
	cur, err := findAlias(ctx, c.aliasRun, c.fs.Arg(0), customProviderName)
	if err != nil {
		return err
	}
	lines := []string{"  its models stay, as self-hosted models added by hand"}
	if cur.HasAPIKey {
		lines = append(lines, "  its stored key is removed; each model keeps its own copy")
	}
	return c.deleteEntry(ctx, cur.Name, lines)
}

func printCustomProviders(w *table, providers []policy.CustomProvider) {
	w.header("NAME\tBACKEND\tDISCOVER\tREAD\tSKIPPED\tERROR")
	for _, c := range providers {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", c.Name, dash(c.Backend), yesNo(c.Discover),
			localTime(c.ReadAt), len(c.Skipped), readError(c.Error))
	}
}

func printCustomProvider(w *table, c policy.CustomProvider) {
	show(w, "name", c.Name)
	showIfSet(w, "display name", c.DisplayName)
	show(w, "provider", c.ProviderName())
	show(w, "backend", c.Backend)
	show(w, "kind", c.Kind)
	showIfSet(w, "location", c.Location)
	show(w, "credential", storedOrNot(c.HasAPIKey))
	show(w, "discover", yesNo(c.Discover))
	show(w, "read", localTime(c.ReadAt))
	if c.Error != "" {
		show(w, "error", style.bad(oneLine(c.Error)))
	}
	// Each with why, so the administrator can add it by hand under an alias
	// of their own.
	for _, s := range c.Skipped {
		show(w, "skipped", strings.TrimSpace(s))
	}
}

func readError(msg string) string {
	if msg == "" {
		return "-"
	}
	return style.bad(firstLine(msg))
}

// storedOrNot says whether a key is stored, never what it is.
func storedOrNot(has bool) string {
	if has {
		return "stored"
	}
	return "-"
}
