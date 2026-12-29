package cli

// Help is structured so the answer fits the question: `keera` prints the
// summaries, `keera help <command>` one section, and `keera help <command>
// <subcommand>` one verb. Flags are described on each command's FlagSet; this
// file adds which verb reads which flag.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// The flags add and set both read.
var (
	modelFieldFlags = []string{
		"provider", "backend", "product-id", "backend-model", "kind",
		"display-name", "description", "max-context-tokens", "max-in-flight", "release-date", "location",
		"capabilities", "price-in", "price-out", "price-cached", "price-cache-write", "price-audio",
	}
	mcpFieldFlags            = []string{"endpoint", "description", "auth-header", "api-key"}
	customProviderFieldFlags = []string{"backend", "display-name", "kind", "location", "api-key"}
	filterFieldFlags         = []string{
		"mode", "model", "prompt", "rules", "description",
		"endpoint", "language", "entities", "refuse", "score-threshold", "location",
		"auth-header", "api-key",
	}
	// routeStepFlags let a router be written without a file.
	routeStepFlags = []string{
		"mode", "model", "destinations", "prompt", "fallback", "no-fallback",
		"header", "values", "stick",
	}
	routerFlags = slices.Concat([]string{"file", "display-name", "description", "step"},
		routeStepFlags, []string{"json"})
)

type command struct {
	name    string
	aliases []string
	summary string
	// prose explains the idea rather than the syntax.
	prose string
	// A command without subs, such as `keera usage`, names its flags in args
	// and flags instead.
	subs     []subcommand
	args     string
	flags    []string
	examples []string
	// hidden keeps a command out of the overview.
	hidden bool
}

type subcommand struct {
	name string
	// aliases are the other spellings the dispatcher accepts, on top of
	// commonAliases.
	aliases []string
	args    string
	summary string
	// flags names the flags this verb reads. help_test checks them against
	// the real FlagSet.
	flags    []string
	prose    string
	examples []string
	// hidden keeps a verb that only other programs run, such as ssh's
	// ProxyCommand, out of the usage list. Its own help still works.
	hidden bool
}

// commonAliases let the same word work on every command.
var commonAliases = map[string][]string{
	"list": {"ls"}, "delete": {"rm", "remove"}, "set": {"edit", "update"},
	"create": {"add", "new"}, "add": {"create", "new"}, "show": {"get"},
	"check": {"probe", "test"}, "report": {"stats"},
}

func (s subcommand) otherNames() []string {
	return append(slices.Clone(commonAliases[s.name]), s.aliases...)
}

const tagline = "keera - administer a Keera Gateway"

// commands is in overview order: set-up first, then what sits in front of a
// request, then the reports.
var commands = []command{
	{
		name:    "login",
		summary: "sign in to a deployment through its identity provider or a passkey",
		args:    "[flags]",
		flags:   []string{"provider", "no-browser"},
		prose: "Opens a browser and signs you in, so commands run as you and the audit log " +
			"names you. --url also makes that gateway the default for every later command.\n\n" +
			"A command talks to the gateway --url names, else KEERA_CONTROL_URL, else the " +
			"one you last signed in to, else the hosted one. KEERA_OPERATOR_KEY, the " +
			"deployment's own credential, wins over a sign-in, but only goes to a " +
			"gateway --url or KEERA_CONTROL_URL names. 'keera whoami' says which " +
			"gateway and credential are in use. See https://docs.keera.ch/reference/cli/.",
		examples: []string{
			"keera login                # the gateway the other commands talk to",
			"keera login --url https://keera.example.ch",
			"keera login --no-browser   # a terminal with no browser on it",
		},
	},
	{
		name:    "logout",
		summary: "end this machine's sign-in",
		args:    "[flags]",
		flags:   []string{"all"},
		prose: "Deletes this machine's credential and tells the gateway to forget it. " +
			"With --all, every sign-in this account holds anywhere - every other machine, " +
			"and the panel in every browser.",
	},
	{
		name:    "whoami",
		summary: "who you are signed in as, and to which gateway",
		args:    "[flags]",
		flags:   []string{"json"},
		prose: "Run it when something is refused, to see which credential this shell uses " +
			"and which deployment it talks to.",
	},
	{
		name:    "doctor",
		summary: "check a deployment end to end and say what is missing",
		args:    "[flags]",
		flags:   []string{"probe", "json"},
		prose: "One command for \"why does this not work\". It reads the deployment's " +
			"configuration and an organisation's models and says what is missing, with the thing to do " +
			"about each. It changes nothing, so it is safe against live traffic.\n\n" +
			"--probe also asks every enabled model to answer. That is the only check that " +
			"catches the failure which quietly breaks coding agents: a backend returning " +
			"prose where a tool call was asked for. It costs a generation per model, so it " +
			"is not the default.",
		examples: []string{
			"keera doctor",
			"keera doctor --probe",
		},
	},
	{
		name:    "org",
		aliases: []string{"orgs"},
		summary: "organisations: one per customer, or one for the whole deployment",
		prose: "An organisation's --domain, the part of an address after the @, places a " +
			"sign-in in it. Once there are two organisations, an address matching no domain " +
			"is refused, so set it on each, the first one included. See https://docs.keera.ch/operate/sign-on/.\n\n" +
			"Every other command acts on one organisation: the one 'org switch' chose. A " +
			"person can be in several, with a role in each. KEERA_ORG chooses one for a " +
			"single shell or a pipeline. An organisation is named by its name or its id, " +
			"wherever a command takes one.",
		subs: []subcommand{
			{
				name: "create", args: "<name>", summary: "create an organisation",
				flags: []string{"domain", "json"},
			},
			{name: "list", summary: "the organisations you can work in", flags: []string{"json"}},
			{
				name: "switch", aliases: []string{"use"}, args: "[<org>]", summary: "work in another organisation",
				flags: []string{"all"},
				prose: "Takes an id or a name. You keep the role you have there, and choosing an " +
					"organisation that invited you joins it. The browser keeps its own choice. " +
					"An operator works in every organisation, so for them it only sets the one " +
					"commands act on, and --all goes back to every one.",
			},
			{
				name: "set", aliases: []string{"rename"}, args: "[<org>]", summary: "rename it, or set the email domain whose sign-ins land in it",
				flags: []string{"name", "domain", "no-domain", "lift-limit", "json"},
				prose: "Names are unique, ignoring case. Everything refers to an organisation " +
					"by its id, so a rename changes only what it is called. The old name stays " +
					"in the audit log. An organisation somebody created by signing up is " +
					"limited until it buys credit, or until an operator lifts the limit. " +
					"--lift-limit opens the models and MCP servers inside this deployment's " +
					"network. Without card payments it also opens the models " +
					"on the deployment's own provider keys.",
			},
			{
				name: "delete", args: "<org>", summary: "delete an organisation and everything in it",
				flags: []string{"yes", "json"},
				prose: "Only an operator deletes one here. An administrator deletes their own " +
					"organisation in the panel, under Settings, once the operator has settled what " +
					"still binds it, such as an invoice or a recurring charge.",
			},
		},
		examples: []string{
			`keera org create "Example Bank" --domain example.ch`,
			`keera org set "Example Bank" --name "Example Bank AG"`,
			`keera org switch "Example Bank"`,
		},
	},
	{
		name:    "project",
		aliases: []string{"projects"},
		summary: "projects inside an organisation",
		prose: "A project groups keys, usually those of one product or one group of people, so " +
			"that budgets and reports line up with how the organisation works. The guardrails " +
			"on a project apply to every key in it. Every key is in a project. An " +
			"organisation starts with one, called 'Default', which is a project like any " +
			"other. A key created without --project goes in the organisation's oldest " +
			"project. An organisation with no projects cannot have keys.",
		subs: []subcommand{
			{
				name: "create", args: "<name>", summary: "create a project",
				flags: []string{"description", "json"},
			},
			{name: "list", summary: "every project", flags: []string{"json"}},
			{
				name: "set", aliases: []string{"rename"}, args: "<project>",
				summary: "rename a project or change its description",
				flags:   []string{"name", "description", "json"},
				prose: "Names are unique in an organisation. The name is a label: keys, " +
					"guardrails, spend and every usage row hold the project by its id, so a " +
					"rename changes only what reports are headed. The old name stays in the " +
					"audit log.",
			},
			{
				name: "delete", args: "<project>", summary: "delete a project whose keys are all revoked",
				flags: []string{"yes", "json"},
				prose: "Refused while any key in the project is not revoked, expired ones " +
					"included: deleting it would take those credentials with it. Revoke them first. " +
					"A key cannot change " +
					"project, so create a new one in another project for anything that still " +
					"needs one. Revoked keys stay as history, under no project.",
			},
		},
		examples: []string{
			`keera project create payments --description "The payments platform"`,
			`keera project set payments --name payments-platform`,
		},
	},
	{
		name:    "user",
		aliases: []string{"users"},
		summary: "people, and what they may do",
		prose: "A person is added so that a key can be attributed to them, which is what puts " +
			"a name on spend and in the audit log. Where a directory group decides the role, " +
			"'user role' is refused: the next sign-in would undo it. A person is named by " +
			"their email or their id.",
		subs: []subcommand{
			{
				name: "add", aliases: []string{"invite"}, args: "<email>", summary: "add a person",
				flags: []string{"role", "external-id", "passkey", "json"},
				prose: "They sign in through the identity provider. With --passkey, or on a " +
					"gateway with no identity provider, they sign in with a passkey instead, " +
					"and the command prints a set-up link to send them. Passkeys need " +
					"KEERA_PASSKEYS on the gateway, and an administrator can only add passkey " +
					"accounts at their organisation's email domain.",
			},
			{
				name: "list", summary: "everyone in the organisation who is not disabled",
				flags: []string{"all", "json"},
			},
			{
				name: "role", aliases: []string{"set-role"}, args: "<user> <member|admin>",
				summary: "change what a person may do; signs them out",
				flags:   []string{"json"},
			},
			{
				name: "disable", aliases: []string{"offboard"}, args: "<user>",
				summary: "turn a person off, for when they leave",
				flags:   []string{"yes", "json"},
				prose: "They are signed out and their keys revoked; leaving the directory alone " +
					"does not revoke keys. See https://docs.keera.ch/manage/users/.",
			},
			{
				name: "enable", args: "<user>", summary: "let a disabled person sign in again",
				flags: []string{"json"},
				prose: "Their old keys stay revoked, so they start with none. Their passkeys " +
					"are gone too: send them a new set-up link.",
			},
			{
				name: "passkey-link", aliases: []string{"passkey"}, args: "<user>",
				summary: "a new set-up link, to add a passkey",
				flags:   []string{"json"},
				prose: "For a new device, or after a lost passkey. It works once, for 24 hours, " +
					"and replaces any earlier link. Someone who has not signed in yet becomes " +
					"a passkey account. A directory account is refused: leaving the directory " +
					"has to lock them out.",
			},
		},
	},
	{
		name:    "key",
		aliases: []string{"keys"},
		summary: "API keys, and who they belong to",
		prose: "Spend, rate limits and usage are counted per key. A key also belongs to a " +
			"person: you, unless --user " +
			"names someone else or --no-user nobody. That is what makes 'keera usage --by " +
			"user' say anything, and what puts the key on its holder's own screens.\n\n" +
			"A key's secret is shown once, when it is activated. Nothing can print it again.",
		subs: []subcommand{
			{
				name: "create", args: "<name>", summary: "create an API key",
				flags: []string{
					"project", "user", "no-user", "pending", "expires",
					"subscription", "json",
				},
				prose: "The name says what the key is for. The panel, the reports and the audit " +
					"log show it in place of the key.\n\n" +
					"A key is activated when it is created, and its secret printed. With " +
					"--pending it is left for the person it belongs to instead: it has no " +
					"secret until it is activated, and only whoever activates it sees it.\n\n" +
					"For a member's --subscription key, add --user; their 'keera connect " +
					"claude-code --subscription' takes it over. See https://docs.keera.ch/operate/claude-plans/.\n\n" +
					"Only an administrator creates keys. A member activates, renames, rotates " +
					"and revokes their own.",
				examples: []string{
					`keera key create "Ada's laptop" --project payments --user ada@example.ch --pending`,
					`keera key create "CI pipeline" --no-user`,
				},
			},
			{
				name: "activate", args: "<key>", summary: "give a pending key its secret, and print it once",
				flags: []string{"json"},
				prose: "For a key created with --pending. The person it belongs to activates it, " +
					"and so may an administrator. 'keera connect claude-code' activates one " +
					"for you when you have one.",
				examples: []string{`keera key activate "Ada's laptop"`},
			},
			{
				name: "list", summary: "the keys that are not revoked", flags: []string{"project", "all", "json"},
				prose: "Expired and pending keys are listed too. --all adds the revoked ones.",
			},
			{
				name: "set", aliases: []string{"rename"}, args: "<key>",
				summary: "rename a key",
				flags:   []string{"name", "json"},
				prose: "The name is only a label. The key, its guardrails and its usage stay " +
					"as they are. The old name stays in the audit log. A member may rename " +
					"their own keys; an administrator any key in the organisation.",
				examples: []string{`keera key set "Ada's laptop" --name "Ada's old laptop"`},
			},
			{
				name: "revoke", aliases: []string{"delete", "rm", "remove"}, args: "<key>", summary: "stop a key working",
				flags: []string{"yes", "json"},
				prose: "A name finds the working key with that name in this organisation. " +
					"Where more than one has it, the ids are listed rather than one of them " +
					"picked. An id out of 'keera key list' names a key outright, and with " +
					"--yes needs nothing else.\n\n" +
					"Revoking is immediate and cannot be undone: whatever holds the key is " +
					"refused from its next call, and nothing can print it again. To replace " +
					"a key without an outage, rotate it instead.",
			},
			{
				name: "rotate", args: "<key>",
				summary: "replace a key with an identical one and revoke it",
				flags:   []string{"name", "expires", "yes", "json"},
				prose: "For a key that has leaked, and for the ordinary rotation a policy asks " +
					"for. A name finds the working key with that name; an id out of " +
					"'keera key list' names a key outright. --name and --expires override " +
					"what it had; everything else, including its project, its guardrails and " +
					"what it spent, is carried over. A member may rotate their own keys, " +
					"but not choose --expires: the new key ends when the old one would " +
					"have.\n\n" +
					"The old key stops working at once, so it asks for the key's name first; " +
					"--yes skips that, for a script.",
			},
		},
	},
	{
		name:    "control-key",
		aliases: []string{"control-keys"},
		summary: "keys your own applications use on the control API",
		prose: "A control key lets an application call the control API for this " +
			"organisation, as 'Authorization: Bearer keera_ctl_...'. It belongs to the " +
			"organisation, not to a person, so it keeps working when whoever created it " +
			"leaves. It is not an API key: it reaches the control API, never the models.\n\n" +
			"Only an administrator, signed in as themselves, creates, rotates, renames and " +
			"revokes control keys. A control key cannot manage control keys. See https://docs.keera.ch/manage/control-keys/.",
		subs: []subcommand{
			{
				name: "create", args: "<name>", summary: "create a control key, and print it once",
				flags: []string{"role", "expires", "json"},
				prose: "The name says which application holds the key. The audit log names the " +
					"key by it.\n\n" +
					"--role admin can do what an administrator can. --role member can do what a " +
					"member can, but belongs to no person, so it sees nobody's own requests. " +
					"--role viewer reads what an administrator reads and changes nothing.\n\n" +
					"A key lasts 90 days unless --expires says otherwise; '--expires never' " +
					"keeps it until it is revoked.",
				examples: []string{
					`keera control-key create "billing sync" --role viewer`,
					`keera control-key create "provisioning" --role admin --expires never`,
				},
			},
			{
				name: "list", summary: "the control keys that are not revoked", flags: []string{"all", "json"},
				prose: "Expired keys are listed too. --all adds the revoked ones.",
			},
			{
				name: "set", aliases: []string{"rename"}, args: "<key>",
				summary: "rename a control key",
				flags:   []string{"name", "json"},
				prose: "The key keeps working as it is. Later audit entries name it by its " +
					"new name; the old entries keep the old one.",
				examples: []string{`keera control-key set "billing sync" --name "ledger sync"`},
			},
			{
				name: "rotate", args: "<key>",
				summary: "replace a control key with a new one and revoke it",
				flags:   []string{"name", "expires", "yes", "json"},
				prose: "The new key keeps the old one's role and name, and lasts as long as the " +
					"old one was given, counted from now. --name and --expires override that.\n\n" +
					"The old key stops working at once, so it asks for the key's name first; " +
					"--yes skips that, for a script. To switch with no outage instead, create " +
					"a new key, put it in the application, then revoke the old one.",
				examples: []string{`keera control-key rotate "billing sync"`},
			},
			{
				name: "revoke", aliases: []string{"delete", "rm", "remove"}, args: "<key>",
				summary: "stop a control key working",
				flags:   []string{"yes", "json"},
				prose: "A name finds the working key with that name; an id out of " +
					"'keera control-key list' names a key outright. Revoking is immediate and " +
					"cannot be undone.",
			},
		},
	},
	{
		name:    "model",
		aliases: []string{"models"},
		summary: "the models clients can call; 'keera custom-provider' adds your own backends",
		prose: "Clients name an alias like 'keera-speed', never a backend model id and never an " +
			"inference URL. That is what lets the model behind an alias be swapped without any " +
			"developer changing anything.\n\n" +
			"Models belong to an organisation, and only it can call them. Its administrators " +
			"add, change and remove them.\n\n" +
			"A new organisation starts with a copy of each model in the template file " +
			"(KEERA_MODELS_FILE). The copies are its own, to change or remove like any " +
			"other. 'keera model apply' adds the models of a file to an organisation that " +
			"already exists. 'keera custom-provider' adds a backend of your own, and can add " +
			"the models it lists and keep them in line with it.\n\n" +
			"--description says what a model is for. Clients see it, and a router's " +
			"instruction step reads it to choose between models.\n\n" +
			"--capabilities says what a chat model can do beyond text: tools, if it calls " +
			"tools, as coding agents need, vision, if it reads images, and reasoning, if it " +
			"takes a reasoning effort. A gate on a model that reads images is shown them " +
			"too, and Keera Chat offers an effort only for a model that takes one. " +
			"'keera model check' tests tool calls. " +
			"See https://docs.keera.ch/manage/models/.",
		subs: []subcommand{
			{name: "list", summary: "the models you can use", flags: []string{"json"}},
			{
				name: "add", args: "<alias>", summary: "add a model",
				flags: slices.Concat(modelFieldFlags,
					[]string{"api-key", "subscription", "disabled", "json"}),
				prose: "--subscription makes each caller's own Claude subscription pay. The " +
					"gateway then forwards the caller's Claude sign-in and stores no API key, " +
					"and only Claude Code signed in to a Claude plan can use the model. See " +
					"https://docs.keera.ch/operate/claude-plans/.",
				examples: []string{
					"keera model add keera-speed --backend http://vllm:8000/v1 \\\n" +
						"    --backend-model Qwen/Qwen2.5-Coder-7B-Instruct --max-context-tokens 32768",
					"keera model add keera-swiss --provider infomaniak --product-id 100234 \\\n" +
						"    --backend-model swiss-ai/Apertus-v1.5-70B --api-key @-",
					"keera model add claude-opus --provider anthropic \\\n" +
						"    --backend-model claude-opus-5-5 --subscription",
				},
			},
			{
				name: "set", args: "<alias>", summary: "change an existing model",
				flags: slices.Concat(modelFieldFlags,
					[]string{"api-key", "no-api-key", "subscription", "no-subscription", "json"}),
			},
			{name: "enable", args: "<alias>", summary: "serve this model again", flags: []string{"json"}},
			{
				name: "disable", args: "<alias>", summary: "stop serving it, keeping its settings",
				flags: []string{"json"},
			},
			{
				name: "check", args: "<alias>", summary: "probe the live backend end to end",
				flags: []string{"json"},
				prose: "The test for the failure that quietly breaks coding agents: a backend " +
					"answering 200 with prose in 'content' where a tool call was asked for, " +
					"which is what a vLLM parser that does not match its model produces.",
			},
			{name: "delete", args: "<alias>", summary: "delete a model", flags: []string{"yes", "json"}},
			{
				name: "apply", args: "<file>", summary: "add or update every model a template file declares",
				flags: []string{"json"},
				prose: "- reads the file from stdin.",
			},
			{
				name: "validate", aliases: []string{"lint"}, args: "<file>", summary: "validate a template file without a server",
				flags: []string{"json"},
				prose: "- reads the file from stdin.",
			},
			{
				name:    "catalogue",
				summary: "the model catalogue: hosted providers and the models they offer",
				flags:   []string{"json"},
			},
		},
	},
	{
		name:    "custom-provider",
		aliases: []string{"custom-providers"},
		summary: "backends of your own beside the built-in providers, such as a vLLM server",
		// The model line names it, so the overview still fits on a screen.
		hidden: true,
		prose: "A custom provider is a backend you add beside the providers Keera Gateway " +
			"knows. Its models name it as their provider, custom-<name>, and a model on its " +
			"host gets its key: 'keera model add <alias> --provider custom-homelab --backend " +
			"<url> --backend-model <id>' needs no --api-key.\n\n" +
			"With --discover it reads the backend's /models every minute and keeps a model for " +
			"each entry, so a server whose models change needs no edit here. A model it finds " +
			"is added on, under an alias made from its name, and the guardrails decide who " +
			"reaches it. One the backend no longer lists is turned off, and turned on again " +
			"when it is listed again. A model an administrator changed by hand is left as " +
			"they set it.\n\n" +
			"An entry it cannot add, because its alias is taken or cannot be made, is shown " +
			"with why under 'skipped'. Add that model by hand under an alias of your own.\n\n" +
			"A custom provider belongs to one organisation. Its administrators add, change " +
			"and remove it.",
		subs: []subcommand{
			{name: "list", summary: "the custom providers and what discovery last found", flags: []string{"json"}},
			{
				name: "add", args: "<name>", summary: "add a custom provider, and read its list with --discover",
				flags: slices.Concat(customProviderFieldFlags, []string{"discover", "json"}),
				examples: []string{
					"keera custom-provider add homelab --backend http://vllm.internal:8000/v1 \\\n" +
						"    --display-name Homelab --location onprem --discover --api-key @-",
				},
			},
			{
				name: "set", args: "<name>",
				summary: "change an existing custom provider",
				prose: "A new --backend or --api-key also goes to its models. --kind and " +
					"--location apply to the models discovery adds from then on.",
				flags: slices.Concat(customProviderFieldFlags,
					[]string{"discover", "no-discover", "no-api-key", "json"}),
			},
			{
				name: "read", args: "<name>", summary: "read the list now, rather than within the minute",
				flags: []string{"json"},
			},
			{
				name: "delete", args: "<name>", summary: "delete a custom provider, keeping its models",
				flags: []string{"yes", "json"},
			},
		},
	},
	{
		name:    "mcp",
		summary: "the MCP servers agents call tools on, and their calls",
		prose: "The gateway stands in front of MCP servers as it does in front of models. A " +
			"client reaches one at <gateway>/api/mcp/<alias> with its Keera key; the gateway " +
			"holds the server's own credential, shows the client only the tools its " +
			"guardrail allows, runs its filters over what a call sends, and records every " +
			"call without its content.\n\n" +
			"Which tools a scope may call is a guardrail: 'keera guardrail set project payments " +
			"--tools github/search_code,jira'. A server's alias allows all its tools; " +
			"alias/tool allows one.\n\n" +
			"A server belongs to one organisation, and only its keys reach it. Its " +
			"administrators add, change and remove it.",
		subs: []subcommand{
			{name: "list", summary: "the MCP servers", flags: []string{"json"}},
			{
				name: "add", args: "<alias>", summary: "add an MCP server",
				flags: slices.Concat(mcpFieldFlags, []string{"disabled", "json"}),
				examples: []string{
					"keera mcp add github --endpoint https://api.githubcopilot.com/mcp/ \\\n" +
						"    --description \"Issues and pull requests\" --api-key @-",
				},
			},
			{
				name: "set", args: "<alias>",
				summary: "change an existing server",
				flags:   slices.Concat(mcpFieldFlags, []string{"no-api-key", "json"}),
			},
			{name: "enable", args: "<alias>", summary: "let clients reach this server again", flags: []string{"json"}},
			{
				name: "disable", args: "<alias>", summary: "stop serving it, keeping its settings",
				flags: []string{"json"},
			},
			{
				name: "delete", args: "<alias>", summary: "delete an MCP server",
				flags: []string{"yes", "json"},
			},
			{
				name: "calls", summary: "the tool-call log: which tool, what came of it, how much went each way",
				flags: []string{"server", "tool", "project", "key", "user", "since", "limit", "summary", "json"},
				prose: "For administrators. A member sees the tool calls of their own sessions " +
					"in 'keera session show'.",
				examples: []string{"keera mcp calls --since 1h", "keera mcp calls --summary --since 7d"},
			},
			{
				name: "connect", args: "<alias>", summary: "how to point Claude Code, Codex and others at a server",
				prose: "Prints the lines each client needs. Codex and an mcp.json read the key " +
					"from KEERA_API_KEY when they start. The Claude Code line copies the key " +
					"into Claude Code's settings, because the shell expands it.",
				examples: []string{"keera mcp connect github"},
			},
		},
	},
	{
		name:    "guardrail",
		aliases: []string{"guardrails"},
		summary: "what a scope may do: models, rates, spend, filters, tools",
		prose: "A guardrail is what one scope may do: which models and tools it may reach, how " +
			"fast, how much it may spend, and which filters its requests pass through.\n\n" +
			"They nest: an organisation's is the ceiling a project's fits inside, and a project's " +
			"is the ceiling a key's fits inside. So a scope that sets nothing is not " +
			"unlimited - it is whatever holds it. 'guardrail effective' says which level " +
			"each number came from, and is the thing to read before changing one.\n\n" +
			"'keera limit' and 'keera budget' set one part of a guardrail each. A 0 clears " +
			"that part on this scope, so the level above decides it again. 'guardrail set' " +
			"clears a list or the prompt with its --no- flag.\n\n" +
			"For an organisation the name or id may be left out: it is then the one you are in. A " +
			"project or key named by its name is looked up in that organisation too.",
		subs: []subcommand{
			{
				name: "show", args: "<scope> [<id>]", summary: "what this one scope sets; scope is org, project or key",
				flags: []string{"json"},
			},
			{
				name: "effective", args: "<scope> [<id>]",
				summary: "what a request actually meets, and which level decided each part",
				flags:   []string{"json"},
				prose: "The chain collapsed the way the gateway collapses it, with the level " +
					"that decided each value named beside it.\n\n" +
					"Allow-lists intersect and ceilings take the minimum. Rate limits and " +
					"budgets are not merged: each level is checked on its own. " +
					"System prompts and filters add up, outermost first.",
				examples: []string{`keera guardrail effective key "Ada's laptop"`},
			},
			{
				name: "set", args: "<scope> [<id>]", summary: "change what a scope may do",
				flags: []string{
					"models", "no-models", "locations", "no-locations", "requests", "tokens", "per",
					"budget", "period", "throttle-requests", "throttle-tokens", "system-prompt",
					"no-system-prompt", "filters", "no-filters", "tools", "no-tools", "json",
				},
				prose: "--locations allows models by where they run instead of by name, such as " +
					"ch for Switzerland, eu for the European Union or onprem for models the " +
					"deployment serves itself. It " +
					"also holds for every model a router may reach and for the models of the " +
					"filters the scope runs. 'keera model list' shows each model's location.",
				examples: []string{
					"keera guardrail set project payments --models keera-speed --requests 120 \\\n" +
						"    --budget 500 --period month",
					"keera guardrail set project payments --locations ch,onprem",
					"keera guardrail set org --locations ch,eu,onprem",
				},
			},
		},
	},
	{
		name:    "limit",
		aliases: []string{"limits"},
		summary: "a scope's rate limits, on their own",
		args:    "<scope> [<id>] [flags]",
		flags:   []string{"requests", "tokens", "per", "json"},
		prose: "Sets only the rate limits of a guardrail, with fewer flags than 'guardrail " +
			"set'.\n\n" +
			"A scope may have one rate limit per minute, per day and per month. --per says " +
			"which one the flags set, and is minute when left out; the others stay. A minute " +
			"refills as it goes; a day or a month starts again at midnight UTC or on the 1st.\n\n" +
			"With no flags it prints every rate limit that applies to the scope, and which " +
			"level set it.",
		examples: []string{
			"keera limit project payments --requests 120",
			`keera limit key "Ada's laptop" --tokens 2000000 --per day`,
			`keera limit key "Ada's laptop" --tokens 0 --per day`,
			`keera limit key "Ada's laptop"`,
		},
	},
	{
		name:    "budget",
		aliases: []string{"budgets"},
		summary: "a scope's budgets, on their own",
		args:    "<scope> [<id>] [flags]",
		flags:   []string{"budget", "period", "throttle-requests", "throttle-tokens", "json"},
		prose: "The spending part of 'guardrail set', and nothing else. Spend past a budget " +
			"is refused with 402, not 429: a client reading it as \"slow down\" would retry " +
			"against a limit that only moves when the period rolls over.\n\n" +
			"A scope may have one budget per day and one per month. --period says which one " +
			"--budget sets, and is month when left out; the other stays.\n\n" +
			"With --throttle-requests or --throttle-tokens, a spent budget slows requests to " +
			"that many per minute instead of refusing them, until it resets. Requests over " +
			"that rate get 429, and spend can pass the budget. Set both to 0 to refuse " +
			"again.\n\n" +
			"Budgets do not merge. An organisation's and a project's are two limits, and both " +
			"have to hold. With no flags it prints every budget that applies to the scope, " +
			"and which level set it.",
		examples: []string{
			"keera budget project payments --budget 500",
			"keera budget project payments --budget 30 --period day",
			"keera budget project payments --throttle-requests 5 --throttle-tokens 50000",
			"keera budget org",
		},
	},
	{
		name:    "filter",
		aliases: []string{"filters"},
		summary: "what a request may contain, before it is forwarded",
		prose: "A filter reads each request a guardrail applies it to, before it is forwarded. " +
			"--mode rewrite (the default) uses a small model to take data out, and --mode gate " +
			"one to refuse the request; --mode pattern applies --rules in the gateway and costs " +
			"nothing. --mode endpoint asks a service such as Presidio's analyzer where the " +
			"names and numbers are, and replaces each with its type, such as <PERSON>. " +
			"See https://docs.keera.ch/manage/filters/.",
		subs: []subcommand{
			{name: "list", summary: "this organisation's filters", flags: []string{"json"}},
			{
				name: "add", args: "<alias>", summary: "add a filter",
				flags: slices.Concat(filterFieldFlags, []string{"shadow", "json"}),
				prose: "A pattern filter's --rules are one rule per line: an expression, '=>', " +
					"then what each match becomes - or 'REFUSE: why' to drop the request. " +
					"@path reads them from a file.\n\n" +
					"  (?i)\\bsk-[a-z0-9]{20,}\\b                  => [CREDENTIAL]\n" +
					"  \\b[A-Z]{2}\\d{2}(?:[ ]?[A-Z0-9]{4}){2,7}\\b => [IBAN]\n" +
					"  (?i)\\bexport all customers\\b              => REFUSE: that moves the customer list out\n\n" +
					"A new filter enforces. With --shadow it starts in shadow instead: it runs " +
					"and enforces nothing, the request is forwarded as it was sent, and " +
					"'report' says what it would have done. That is how an instruction is " +
					"tuned against a week of an organisation's own traffic rather than against " +
					"three sample segments. 'set --no-shadow' turns it on; the answers do not " +
					"change, only whether they are acted on.",
				examples: []string{
					"keera filter add redact-keys --mode pattern --rules @redact.rules",
					"keera filter add no-client-data --mode gate --model keera-speed \\\n" +
						"    --prompt 'Refuse anything naming a client.'",
					"keera filter add presidio --mode endpoint --language de \\\n" +
						"    --endpoint http://presidio-analyzer:3000/analyze --location onprem \\\n" +
						"    --entities PERSON,IBAN_CODE,CREDIT_CARD --refuse CREDIT_CARD",
				},
			},
			{
				name: "set", args: "<alias>", summary: "change an existing filter",
				flags: slices.Concat(filterFieldFlags, []string{"no-api-key", "shadow", "no-shadow", "json"}),
			},
			{
				name: "check", args: "<alias>", summary: "run it over a sample and show what it did",
				flags: []string{"json"},
			},
			{
				name: "try", args: "<alias> <prompt>...", summary: "send your own prompts through it and see why it decided",
				flags: []string{"json"},
				prose: "Each prompt is sent as a request of its own. For each, it shows what the " +
					"filter would do, how sure a gate was, the whole prompt its model was " +
					"sent, and what it thought and answered. A model that shows no reasoning " +
					"is asked why afterwards, which costs one more generation. @path reads a " +
					"prompt from a file, @- from stdin. Nothing is stored. See " +
					"https://docs.keera.ch/manage/filters/.",
				examples: []string{
					"keera filter try no-client-data 'Summarise the Meier account' 'Rename tmp2'",
					"keera filter try redact-keys @stacktrace.txt",
				},
			},
			{
				name: "report", args: "<alias>", summary: "what it has done to real traffic",
				flags: []string{"since", "json"},
			},
			{
				name: "delete", args: "<alias>", summary: "delete a filter",
				flags: []string{"yes", "json"},
			},
		},
	},
	{
		name:    "router",
		aliases: []string{"routers"},
		summary: "what clients call: filters, route steps, limits and models in order",
		prose: "A router is a tree of steps a request goes through when a client names it: " +
			"filters, route steps, rate limits, budgets, system prompts and mirrors, each " +
			"branch ending at a model. A " +
			"route step picks the model, by instruction (a small model reads the request), " +
			"size, header, weighted, fallback, latency or least-busy, and branches by the model it " +
			"chose. A mirror step copies a share of requests to another model in the " +
			"background, to try it on real traffic; the client never sees that answer. A " +
			"limit branches by whether the request is within it. The steps are written as " +
			"JSON; the simplest router is one route step, which the route flags write for " +
			"you. The key's guardrails still apply around it. See https://docs.keera.ch/manage/routers/.",
		subs: []subcommand{
			{name: "list", summary: "this organisation's routers", flags: []string{"json"}},
			{
				name: "show", args: "<alias>", summary: "one router, drawn as a tree",
				flags: []string{"json"},
				prose: "--json prints it in the shape 'add --file' and 'set --file' read.",
			},
			{
				name: "add", args: "<alias>", summary: "add a router",
				flags: routerFlags,
				prose: "--file holds the first step, or a whole router with 'start'. A " +
					"step without an id gets one from its kind. A limit counts under its id, " +
					"so give each limit an id of its own to keep its counts when the " +
					"router changes. Without --file, the route flags make a router of one " +
					"route step. With --fallback a request it cannot place goes to a named " +
					"destination anyway; with --no-fallback it is refused.",
				examples: []string{
					"keera router add auto --model keera-decider \\\n" +
						"    --destinations keera-speed,keera-frontier --fallback keera-speed \\\n" +
						"    --prompt @route.txt --display-name Auto",
					"keera router add ha --mode fallback --destinations keera-local,hosted-frontier",
					"keera router add bysize --mode size --destinations keera-speed:4k,keera-frontier",
					"keera router add byapp --mode header --header X-Keera-Route \\\n" +
						"    --values cheap=keera-speed,hard=keera-frontier --fallback keera-speed",
					"keera router add canary --mode weighted \\\n" +
						"    --destinations keera-speed:95,keera-speed-next:5",
					"keera router add guarded --file guarded.json",
					"keera router show guarded --json > guarded.json   # edit, then 'set'",
				},
			},
			{
				name: "set", args: "<alias>", summary: "change the steps or names of an existing router",
				flags: routerFlags,
				prose: "The route flags change one route step and keep the rest of the tree. " +
					"--step says which, when the router has more than one.",
				examples: []string{
					"keera router set guarded --file guarded.json",
					"keera router set auto --destinations keera-speed,keera-frontier,keera-large",
				},
			},
			{
				name: "check", args: "<alias>", summary: "put sample prompts through its route steps and show where each went",
				flags: []string{"step", "json"},
				prose: "On a route step that reads nothing, it asks each destination in turn " +
					"whether it is there and in what order it would be tried.",
			},
			{
				name: "try", args: "<alias> <prompt>...", summary: "send your own prompts through its route steps and see why each went where it did",
				flags: []string{"step", "json"},
				prose: "Only instruction steps read a prompt, so only they are tried. For each " +
					"prompt, it shows the destination chosen, every destination's share, and " +
					"the whole prompt the deciding model was sent, and what it thought and " +
					"answered. A model that shows no reasoning is asked why afterwards, which " +
					"costs one more generation. @path reads a prompt from a file, @- from " +
					"stdin. Nothing is stored. See https://docs.keera.ch/manage/routers/.",
				examples: []string{
					"keera router try auto 'rename tmp2 to total' 'plan an online migration'",
				},
			},
			{
				name: "report", args: "<alias>", summary: "how much went through it, and which models answered",
				flags: []string{"since", "json"},
			},
			{
				name: "delete", args: "<alias>", summary: "delete a router",
				flags: []string{"yes", "json"},
			},
		},
	},
	{
		name:    "usage",
		summary: "usage and cost, grouped however you ask",
		args:    "[flags]",
		flags:   []string{"by", "model", "project", "key", "user", "since", "json"},
		examples: []string{
			"keera usage --by model",
			"keera usage --by user --since 7d",
			"keera usage --by key --project payments",
		},
	},
	{
		name:    "billing",
		summary: "the bill and the credit for the deployment's own provider keys",
		prose: "Calls to models on a provider key the deployment holds are billed at the " +
			"provider's list price. On a deployment that takes payments, organisations pay " +
			"for them in advance, in CHF, by card through PostFinance Checkout. Without " +
			"credit, such models are refused; the organisation's own models still work. " +
			"See https://docs.keera.ch/manage/billing/.",
		subs: []subcommand{
			{
				name: "report", aliases: []string{"list", "ls"}, summary: "one month's bill",
				flags: []string{"month", "json"},
				prose: "Amounts are in CHF. Keera Agents' machines, when it bills here, are rows of " +
					"their own after the models, with their quantity. 'keera billing' on its own is this.",
				examples: []string{"keera billing", "keera billing --month 2026-09 --json"},
			},
			{
				name: "credit", aliases: []string{"balance", "account"},
				summary: "the balance, the saved card, the automatic top-up and the latest payments",
				flags:   []string{"json"},
			},
			{
				name: "topup", aliases: []string{"pay"},
				summary: "pay for credit: prints the payment page to open",
				flags:   []string{"amount", "save-card", "json"},
				prose: "VAT, if the deployment charges it, and a transaction fee are added on " +
					"top. The fee is not credited. The credit is added " +
					"once PostFinance says the payment went through. --save-card keeps the card " +
					"for automatic top-ups, and replaces a card saved before.",
				examples: []string{"keera billing topup --amount 100 --save-card"},
			},
			{
				name: "auto-topup", summary: "charge the saved card when the balance runs low",
				flags:    []string{"below", "amount", "off", "json"},
				examples: []string{"keera billing auto-topup --below 50 --amount 200", "keera billing auto-topup --off"},
				prose: "When a charge fails, no other is tried until the setting is saved " +
					"again or someone pays for credit. A grant does not count.",
			},
			{
				name: "forget-card", aliases: []string{"remove-card"},
				summary: "remove the saved card, which stops the automatic top-up",
				flags:   []string{"yes", "json"},
				prose: "The card is removed here and at PostFinance. 'keera billing topup " +
					"--save-card' saves a new one. An organisation with recurring charges " +
					"keeps its card.",
			},
			{
				name: "payments", summary: "the payments, newest first",
				flags: []string{"limit", "before", "json"},
				prose: "--before goes back further: it prints the payments older than the one " +
					"given. A full page ends with the command for the next one.",
				examples: []string{
					"keera billing payments --limit 100",
					"keera billing payments --before pay_06c1k2rt8g3m4n5p6q7r8s9t0v",
				},
			},
			{
				name: "receipt", args: "<payment>",
				summary: "save the receipt of a paid payment, as a PDF",
				flags:   []string{"output"},
				prose: "The receipt is the invoice PostFinance Checkout makes for the payment. " +
					"'keera billing payments' lists the ids. A grant has no receipt.",
				examples: []string{
					"keera billing receipt pay_06c1k2rt8g3m4n5p6q7r8s9t0v",
					"keera billing receipt pay_06c1k2rt8g3m4n5p6q7r8s9t0v --output september.pdf",
				},
			},
			{
				name: "grant", summary: "add credit without a payment, or take some away (operators)",
				flags: []string{"amount", "note", "org", "json"},
				prose: "For a trial, a refund, or money that came by bank transfer. A negative " +
					"--amount takes credit away. --note is required: it says why, and is shown to " +
					"the organisation.",
				examples: []string{`keera billing grant --org "Example Bank" --amount 50 --note "trial"`},
			},
			{
				name: "charges", summary: "the recurring charges, the first due first",
				flags: []string{"json"},
				prose: "A recurring charge is a fee an operator charges every month or year, " +
					"such as for a dedicated model. Each period is charged to the saved card " +
					"when it starts. While one is due that no saved card can pay, every call " +
					"is refused. See https://docs.keera.ch/manage/billing/#recurring-charges.",
			},
			{
				name: "charge", summary: "charge an organisation every month or year (operators)",
				flags: []string{"org", "name", "amount", "every", "start", "json"},
				prose: "VAT and a transaction fee are added on top, and nothing is credited. " +
					"Without a saved card, the organisation's calls are refused from the first " +
					"day until an administrator pays. A later --start gives it time to.",
				examples: []string{
					`keera billing charge --org "Example Bank" --name "Dedicated model" --amount 2000 --every month`,
					`keera billing charge --org "Example Bank" --name "Support" --amount 12000 --every year --start 2027-01-01`,
				},
			},
			{
				name: "end-charge", args: "<charge>",
				summary: "stop a recurring charge (operators)",
				flags:   []string{"yes", "json"},
				prose: "No further period is charged, and one not paid yet is no longer due. " +
					"Its payments are kept.",
			},
			{
				name: "pay-charge", args: "<charge>",
				summary: "pay a recurring charge now and save the card: prints the payment page to open",
				flags:   []string{"json"},
				prose: "Pays the first period not paid yet. It is how an organisation without " +
					"a card, or whose card was declined, saves one. With a card that works, the " +
					"next period is charged to it when it starts.",
				examples: []string{"keera billing pay-charge charge_06c1k2rt8g3m4n5p6q7r8s9t0v"},
			},
			{
				name:    "invoiced",
				summary: "let an organisation use the keys without credit (operators)",
				flags:   []string{"org", "off", "json"},
				prose:   "For an organisation billed by invoice instead. Its use is still metered.",
				examples: []string{
					`keera billing invoiced --org "Example Bank"`,
					`keera billing invoiced --org "Example Bank" --off`,
				},
			},
		},
	},
	{
		name:    "failures",
		aliases: []string{"failure"},
		summary: "the calls that did not deliver, and what the backend said",
		args:    "[flags]",
		flags:   []string{"kind", "model", "project", "key", "user", "status", "since", "limit", "json"},
		prose: "Each row shows the backend's own message beside the model and the key. The " +
			"status says a call failed; the message says whose problem it is.",
	},
	{
		name:    "session",
		aliases: []string{"sessions"},
		summary: "what agents have been carrying out, one task at a time",
		prose: "A session is the requests one coding agent made working through one task. Nobody " +
			"decides how many requests a task takes, so a cost per request is a number nobody " +
			"can act on and a cost per task is the one that goes into a budget conversation.\n\n" +
			"The grouping is computed when the report is read, from a hash of the conversation " +
			"the gateway records on each request - no prompt is stored - and cut wherever the " +
			"agent went quiet for longer than KEERA_SESSION_GAP.",
		subs: []subcommand{
			{
				name: "list", summary: "one row per task, the costliest first",
				flags: []string{
					"sort", "unhappy", "model", "project", "key", "user", "since", "limit",
					"json",
				},
				prose: "The first column is the id of the task's first request. 'keera session " +
					"show' takes it. --user takes an email or an id.",
			},
			{
				name: "show", args: "<request-id>",
				summary: "one task from beginning to end, named by any request in it",
				flags:   []string{"json"},
				prose: "The id is any request in the task: the first column of 'keera session " +
					"list' or 'keera failures'. 'keera session <id>' is short for it.",
			},
		},
	},
	{
		name:    "audit",
		summary: "who changed what, newest first",
		args:    "[flags]",
		flags:   []string{"action", "actor", "since", "limit", "json"},
		prose: "Every change made in the panel, with this command or through the API, and " +
			"every sign-in. Administrators read their organisation's; operators every one, " +
			"or the one 'org switch' or KEERA_ORG chose. --json has each entry's detail whole.",
		examples: []string{
			"keera audit",
			"keera audit --action key.revoke --since 90d",
			"keera audit --actor ada@example.ch --limit 500",
		},
	},
	{
		name:    "connect",
		summary: "set an editor up for this gateway",
		args:    "[<client>] [flags]",
		flags:   []string{"key", "subscription", "model", "project", "print", "json"},
		prose: "For Claude Code it does everything: it gives this machine a key of its own and " +
			"writes it into ~/.claude/settings.json, with the gateway's address and the models " +
			"the key may use. Running it again replaces the machine's key. A pending key of " +
			"yours is activated for it; without one, an administrator gets a new key, and a " +
			"member is told what to ask for. --print shows the settings instead. " +
			"--subscription sets up Claude Code on a Claude plan; see https://docs.keera.ch/operate/claude-plans/.\n\n" +
			"For any other client it prints the configuration on stdout and the instructions " +
			"on stderr. With no client it lists the ones this deployment can configure.",
		examples: []string{
			"keera connect claude-code",
			"keera connect",
			"keera connect opencode --key laptop",
			"keera connect claude-code --subscription",
		},
	},
	{
		name:    "agent",
		aliases: []string{"agents"},
		summary: "agents in Keera Agents, which carry out tasks on machines of their own",
		prose: "An agent is a model with tools, on a machine of its own in Keera Agents. People " +
			"give it tasks from a chat, a board, a folder, a schedule or 'keera agent ask', and it " +
			"spends on the models through a key of its own. An agent is named by its name or its " +
			"id. Its owner and administrators change it; --access says who may give it work. " +
			"Connecting it to chats, folders and services is done in the Keera Agents panel. " +
			"See https://docs.keera.ch/use/agents/.",
		subs: []subcommand{
			{name: "list", summary: "the organisation's agents", flags: []string{"json"}},
			{name: "show", args: "<agent>", summary: "one agent, what it is connected to, and its schedules", flags: []string{"json"}},
			{
				name: "create", args: "<name>", summary: "create an agent",
				flags: []string{
					"model", "description", "instructions", "tools", "max-steps", "access", "people",
					"budget", "cpu", "memory", "json",
				},
				prose: "Without --tools it has files and memory. shell runs commands on its machine, " +
					"and web reads pages. Without --access only its owner may give it work.",
				examples: []string{
					`keera agent create support --model keera-speed --instructions @support.md`,
					`keera agent create reports --model keera-speed --tools files,memory,shell --access owner`,
				},
			},
			{
				name: "set", aliases: []string{"rename"}, args: "<agent>", summary: "change an agent",
				flags: []string{
					"name", "model", "description", "instructions", "tools", "max-steps", "access", "people",
					"budget", "cpu", "memory", "json",
				},
				prose: "Only what is given changes. Instructions and the model apply from its next task; " +
					"a new size restarts its machine, and its files stay.",
			},
			{
				name: "ask", aliases: []string{"give"}, args: "<agent> <prompt>", summary: "give an agent a task",
				flags: []string{"wait", "json"},
				prose: "@path reads the prompt from a file, @- from stdin. Without --wait it prints the " +
					"task's id and returns; 'keera task show <id> --follow' follows it.",
				examples: []string{
					`keera agent ask support "Summarise yesterday's open tickets" --wait`,
					"keera agent ask reports @brief.md",
				},
			},
			{name: "start", args: "<agent>", summary: "start an agent someone stopped", flags: []string{"json"}},
			{
				name: "stop", args: "<agent>", summary: "stop it taking tasks, keeping its files",
				flags: []string{"json"},
			},
			{
				name: "restart", args: "<agent>", summary: "give it a new machine, keeping its files",
				flags: []string{"json"},
			},
			{
				name: "logs", args: "<agent>", summary: "what its machine printed, such as why it does not start",
				flags: []string{"follow"},
			},
			{
				name: "cost", args: "<agent>", summary: "what its machine cost this month, and an hour of it running",
				flags: []string{"json"},
				prose: "Only on a deployment that bills machine time. The models it calls are billed " +
					"apart, in 'keera usage' and 'keera billing'.",
			},
			{
				name: "take-over", args: "<agent>", summary: "become its owner, as when its owner left (administrators)",
				flags: []string{"json"},
				prose: "It then spends and acts in your name, with a new key.",
			},
			{
				name: "delete", args: "<agent>", summary: "delete an agent, its machine and its schedules",
				flags: []string{"yes", "json"},
			},
		},
		examples: []string{
			"keera agent create support --model keera-speed --instructions @support.md",
			`keera agent ask support "What came in overnight?" --wait`,
			"keera agent logs support --follow",
		},
	},
	{
		name:    "task",
		aliases: []string{"tasks"},
		summary: "the work agents were given, and what came of it",
		prose: "A task is one piece of work for an agent: a chat message, a schedule's run, a card, " +
			"a file or 'keera agent ask'. You see the tasks you asked for and those of the agents " +
			"you may change; administrators see every one.",
		subs: []subcommand{
			{
				name: "list", summary: "the tasks, newest first",
				flags: []string{"agent", "state", "source", "limit", "json"},
			},
			{
				name: "show", args: "<task>", summary: "one task: its prompt, its steps and its answer",
				flags: []string{"follow", "json"},
				prose: "Tool calls and their results show by their first line; --json has them whole. " +
					"--follow prints each step as it comes, until the task ends. Ctrl-C stops " +
					"following, and the task goes on.",
			},
			{
				name: "cancel", args: "<task>", summary: "stop a task that has not ended",
				flags: []string{"json"},
				prose: "Whoever asked for it can, and whoever may change the agent.",
			},
		},
		examples: []string{
			"keera task list --agent support --state failed",
			"keera task show task_06c1k2rt8g3m4n5p6q7r8s9t0v --follow",
		},
	},
	{
		name:    "schedule",
		aliases: []string{"schedules"},
		summary: "give an agent the same task on a timetable",
		prose: "A schedule gives its agent a task with the same prompt each time its cron " +
			"expression comes round, read in its time zone (Europe/Zurich unless one is given). " +
			"It runs as whoever changed it last. Sending each result to a chat is set in the " +
			"Keera Agents panel. A schedule is named by its name or its id.",
		subs: []subcommand{
			{name: "list", summary: "the schedules and when each runs next", flags: []string{"agent", "json"}},
			{
				name: "show", args: "<schedule>", summary: "one schedule: its agent, when it runs and its prompt",
				flags: []string{"json"},
			},
			{
				name: "create", args: "<name>", summary: "create a schedule",
				flags: []string{"agent", "cron", "timezone", "prompt", "json"},
				prose: "The expression has five fields: minute, hour, day of the month, month and " +
					"day of the week. 'keera schedule preview' checks one first.",
				examples: []string{
					`keera schedule create standup --agent reports --cron "0 9 * * 1-5" --prompt @standup.md`,
				},
			},
			{
				name: "set", aliases: []string{"rename"}, args: "<schedule>", summary: "change a schedule",
				flags: []string{"name", "cron", "timezone", "prompt", "json"},
			},
			{name: "enable", args: "<schedule>", summary: "run it again on its timetable", flags: []string{"json"}},
			{name: "disable", args: "<schedule>", summary: "stop running it, keeping it", flags: []string{"json"}},
			{
				name: "run", args: "<schedule>", summary: "give its agent the task now",
				flags: []string{"wait", "json"},
				prose: "It runs as you, and does not move the next run.",
			},
			{
				name: "preview", args: "<cron>", summary: "say when an expression runs, in words and the next five times",
				flags:    []string{"timezone", "json"},
				examples: []string{`keera schedule preview "0 9 * * 1-5"`},
			},
			{
				name: "delete", args: "<schedule>", summary: "delete a schedule",
				flags: []string{"yes", "json"},
			},
		},
	},
	{
		name:    "workspace",
		aliases: []string{"workspaces", "ws"},
		summary: "machines of your own to work in, with a coding agent",
		prose: "A workspace is a machine of yours in Keera Agents, with a coding agent that uses the " +
			"models your key may use and the connectors you give it there. It is pi in a terminal " +
			"in your browser, or VS Code in your browser with Cline. Nothing reaches it from " +
			"outside: 'open', 'forward' and ssh go through Keera Agents with your sign-in, and " +
			"only you get in. A workspace nobody is connected to is put to sleep, keeping its " +
			"files, and wakes when you connect again.",
		subs: []subcommand{
			{name: "list", summary: "your workspaces", flags: []string{"all", "json"}},
			{
				name: "create", args: "<name>", summary: "create a workspace",
				flags: []string{"terminal", "vscode", "model", "description", "cpu", "memory", "disk", "json"},
				prose: "Without --terminal or --vscode it asks which. The model is only the one " +
					"the coding agent starts with.",
			},
			{name: "show", args: "<workspace>", summary: "one workspace and its state", flags: []string{"json"}},
			{
				name: "set", aliases: []string{"rename"}, args: "<workspace>", summary: "rename it, or change its model, experience or size",
				flags: []string{"name", "description", "model", "terminal", "vscode", "cpu", "memory", "json"},
				prose: "A new experience or size restarts it; its files stay. The disk keeps the size " +
					"it was made with.",
				examples: []string{"keera workspace set api --vscode", "keera workspace set api --cpu 4 --memory 8Gi"},
			},
			{name: "start", args: "<workspace>", summary: "start a workspace someone stopped", flags: []string{"json"}},
			{
				name: "stop", args: "<workspace>", summary: "stop a workspace, keeping its files",
				flags: []string{"json"},
			},
			{
				name: "delete", args: "<workspace>", summary: "delete a workspace and every file in it",
				flags: []string{"yes", "json"},
			},
			{
				name: "open", args: "<workspace>", summary: "open it in your browser",
				flags: []string{"port", "no-browser"},
				prose: "Serves the workspace on this machine's loopback, as kubectl port-forward " +
					"does, until Ctrl-C.",
			},
			{
				name: "forward", args: "<workspace> <port>",
				summary: "reach a port in the workspace from this machine, as for a dev server",
				flags:   []string{"port"},
				examples: []string{
					"keera workspace forward api 3000             # a free port on this machine",
					"keera workspace forward api 3000 --port 3000 # the same port here",
				},
			},
			{
				name: "logs", args: "<workspace>", summary: "what its machine printed, such as why it does not start",
				flags: []string{"follow"},
			},
			{
				name: "cost", args: "<workspace>", summary: "what its machine cost this month, and an hour of it running",
				flags: []string{"json"},
				prose: "Only on a deployment that bills machine time. The models it calls are " +
					"billed apart, in 'keera usage' and 'keera billing'.",
			},
			{
				name: "ssh", args: "<workspace>", summary: "sign in to it over SSH",
				prose: "Makes ~/.ssh/keera_ed25519 if this machine has none, and adds it to your keys.",
			},
			{
				name: "configure-ssh", summary: "let ssh, scp and editors reach workspaces as <workspace>.keera",
				prose: "Adds an entry for *.keera at the top of ~/.ssh/config, and adds this machine's " +
					"key to yours. VS Code's Remote-SSH and JetBrains Gateway then work too.",
			},
			{name: "ssh-keys", summary: "the SSH keys that let you into your workspaces", flags: []string{"json"}},
			{
				name: "remove-ssh-key", args: "<key>", summary: "stop a key letting you in",
				flags: []string{"json"},
				prose: "Takes the key's id, fingerprint or name from 'keera workspace ssh-keys'. " +
					"'keera workspace configure-ssh' on that machine adds it again.",
			},
			{
				name: "ssh-proxy", args: "<host>", summary: "what ssh's ProxyCommand runs",
				hidden: true,
			},
		},
		examples: []string{
			"keera workspace create api --vscode",
			"keera workspace open api",
			"keera workspace forward api 3000",
			"keera workspace configure-ssh && ssh api.keera",
		},
	},
	{name: "version", summary: "the build version this command line reports"},
	{name: "help", summary: "help for one command", args: "[<command> [<subcommand>]]", hidden: true},
}

// find also accepts a plural or a habit spelling.
func find(name string) (command, bool) {
	for _, c := range commands {
		if c.name == name || slices.Contains(c.aliases, name) {
			return c, true
		}
	}
	return command{}, false
}

func (c command) sub(name string) (subcommand, bool) {
	for _, s := range c.subs {
		if s.name == name || slices.Contains(s.otherNames(), name) {
			return s, true
		}
	}
	return subcommand{}, false
}

// overview is what `keera` on its own prints, short enough to read without
// scrolling.
func overview(p painter) string {
	var b strings.Builder
	b.WriteString(p.head(tagline) + "\n\n" + p.head("Usage:") +
		"\n  keera <command> [subcommand] [flags]\n\n" + p.head("Commands:") + "\n")
	width := 0
	for _, c := range commands {
		if !c.hidden {
			width = max(width, len(c.name))
		}
	}
	for _, c := range commands {
		if c.hidden {
			continue
		}
		fmt.Fprintf(&b, "  %s  %s\n", padTo(p.cmd(c.name), width), c.summary)
	}
	base, from := resolveBase(defaultGateway())
	b.WriteString("\nRun 'keera help <command>', or 'keera help <command> <subcommand>'.\n")
	b.WriteString("Every listing command also takes --json, and every command --color=never\n" +
		"(or --no-color).\n")
	// Which deployment the commands act on cannot be seen anywhere else.
	fmt.Fprintf(&b, "\nThese commands talk to %s (%s).\n", p.cmd(base), from)
	b.WriteString("Point them elsewhere with --url or KEERA_CONTROL_URL, or sign in: " +
		"keera login --url <your deployment>\n")
	return b.String()
}

// helpText takes a nil fs for a command with no flags.
func helpText(fs *flag.FlagSet, name, subName string) string {
	c, ok := find(name)
	if !ok {
		return overview(style)
	}
	if sub, found := c.sub(subName); found {
		return subHelpText(fs, c, sub)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s - %s\n", style.head("keera "+c.name), c.summary)
	if len(c.subs) > 0 {
		writeSubList(&b, c)
	} else {
		fmt.Fprintf(&b, "\n%s\n  keera %s", style.head("Usage:"), c.name)
		if c.args != "" {
			fmt.Fprintf(&b, " %s", c.args)
		}
		b.WriteString("\n")
	}
	writeProse(&b, c.prose)

	if len(c.subs) == 0 {
		writeFlags(&b, fs, c.flags)
	}
	writeExamples(&b, c.examples)
	if len(c.subs) > 0 {
		fmt.Fprintf(&b, "\nFlags for one of them: %s\n",
			style.cmd("keera help "+c.name+" "+c.subs[0].name))
	}
	return b.String()
}

func subHelpText(fs *flag.FlagSet, c command, sub subcommand) string {
	var b strings.Builder
	title := "keera " + c.name + " " + sub.name
	if sub.args != "" {
		title += " " + sub.args
	}
	fmt.Fprintf(&b, "%s - %s\n", style.head(title), sub.summary)
	writeProse(&b, sub.prose)
	writeFlags(&b, fs, sub.flags)
	writeExamples(&b, sub.examples)
	fmt.Fprintf(&b, "\nMore about 'keera %s': %s\n", c.name, style.cmd("keera help "+c.name))
	return b.String()
}

// visibleSubs are the subcommands a usage list names.
func visibleSubs(c command) []subcommand {
	return slices.DeleteFunc(slices.Clone(c.subs), func(s subcommand) bool { return s.hidden })
}

func writeSubList(b *strings.Builder, c command) {
	b.WriteString("\n" + style.head("Usage:") + "\n")
	subs := visibleSubs(c)
	width := 0
	for _, s := range subs {
		width = max(width, len(s.name)+len(s.args)+1)
	}
	for _, s := range subs {
		line := s.name
		if s.args != "" {
			line += " " + s.args
		}
		// Painted first and padded after, so escapes stay out of the widths.
		fmt.Fprintf(b, "  %s  %s\n",
			padTo(style.cmd("keera "+c.name+" "+line), len("keera ")+len(c.name)+1+width),
			s.summary)
	}
	if also := subAliases(c); len(also) > 0 {
		fmt.Fprintf(b, "\nAlso accepted: %s\n", strings.Join(also, ", "))
	}
}

func writeProse(b *strings.Builder, prose string) {
	if prose == "" {
		return
	}
	b.WriteString("\n")
	for para := range strings.SplitSeq(prose, "\n\n") {
		// A paragraph with its own line breaks is indented, not rewrapped.
		if strings.Contains(para, "\n") {
			b.WriteString(indent(para, "  ") + "\n\n")
			continue
		}
		b.WriteString("  " + wrapAt(para, 2, 2, proseWidth) + "\n\n")
	}
	// The caller's next section opens with its own blank line.
	trimTrailingBlank(b)
}

const proseWidth = 78

// wrapAt starts the first line at column first and indents the rest to
// indent. It counts runes, because the prose holds em-dashes.
func wrapAt(text string, first, indent, width int) string {
	var b strings.Builder
	column := first
	for i, word := range strings.Fields(text) {
		n := len([]rune(word))
		switch {
		case i == 0:
			column = first + n
		case column+1+n > width:
			b.WriteString("\n" + strings.Repeat(" ", indent))
			column = indent + n
		default:
			b.WriteString(" ")
			column += 1 + n
		}
		b.WriteString(word)
	}
	return b.String()
}

func writeFlags(b *strings.Builder, fs *flag.FlagSet, names []string) {
	if fs == nil || len(names) == 0 {
		return
	}
	var present []string
	for _, n := range names {
		if fs.Lookup(n) != nil {
			present = append(present, n)
		}
	}
	if len(present) == 0 {
		return
	}
	b.WriteString("\n" + style.head("Flags:") + "\n")
	writeFlagLines(b, fs, present)
}

func writeFlagLines(b *strings.Builder, fs *flag.FlagSet, names []string) {
	type row struct{ left, usage string }
	rows := make([]row, 0, len(names))
	width := 0
	for _, n := range names {
		f := fs.Lookup(n)
		if f == nil {
			continue
		}
		name, usage := flag.UnquoteUsage(f)
		// flag names a type of its own "value", which says nothing.
		switch f.Value.(type) {
		case *durationFlag:
			name = "duration"
		case *stringList:
			name = "list"
		}
		left := "--" + f.Name
		if name != "" {
			left += " " + name
		}
		if shownDefault(f.DefValue) {
			usage += " (default: " + f.DefValue + ")"
		}
		width = max(width, len(left))
		rows = append(rows, row{left, usage})
	}
	for _, r := range rows {
		fmt.Fprintf(b, "  %s  %s\n", padTo(style.cmd(r.left), width),
			wrapAt(r.usage, width+4, width+4, proseWidth))
	}
}

// shownDefault hides empty, false, zero and negative defaults, which mean "not
// given" here. A duration flag prints "0" when not given.
func shownDefault(def string) bool {
	if def == "" || def == "false" {
		return false
	}
	if n, err := strconv.ParseFloat(def, 64); err == nil {
		return n > 0
	}
	return true
}

func writeExamples(b *strings.Builder, examples []string) {
	if len(examples) == 0 {
		return
	}
	b.WriteString("\n" + style.head("Examples:") + "\n")
	for _, e := range examples {
		for line := range strings.SplitSeq(e, "\n") {
			if line == "" {
				b.WriteString("\n")
				continue
			}
			b.WriteString("  " + example(line) + "\n")
		}
	}
}

// example paints a trailing # comment apart from the command.
func example(line string) string {
	i := strings.Index(line, "#")
	if i < 0 {
		return style.cmd(line)
	}
	code := strings.TrimRight(line[:i], " ")
	return style.cmd(code) + line[len(code):i] + style.muted(line[i:])
}

func indent(text, with string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = with + l
		}
	}
	return strings.Join(lines, "\n")
}

func trimTrailingBlank(b *strings.Builder) {
	s := strings.TrimRight(b.String(), "\n")
	b.Reset()
	b.WriteString(s + "\n")
}

// printHelp is a variable so a test can see the FlagSet a command declares.
var printHelp = func(fs *flag.FlagSet, name, sub string) error {
	fmt.Print(helpText(fs, name, sub))
	return nil
}

// wantsHelp returns the subcommand asked about, empty for the command itself.
// The word "help" counts only where a verb goes, so a project can be called
// "help". It stops at "--", after which every word is positional.
func wantsHelp(args []string) (string, bool) {
	asked := false
	var named []string
	for i, a := range args {
		if a == "--" {
			break
		}
		switch {
		case a == "-h" || a == "--help" || a == "-help" || (a == "help" && i == 0):
			asked = true
		case !strings.HasPrefix(a, "-"):
			named = append(named, a)
		}
	}
	if !asked {
		return "", false
	}
	if len(named) > 0 {
		return named[0], true
	}
	return "", true
}

// suggest returns "" when nothing is near enough, because a wild guess does
// not help.
func suggest(typed string) string {
	best, bestDistance := "", 3
	for _, c := range commands {
		if c.hidden {
			continue
		}
		for _, name := range append([]string{c.name}, c.aliases...) {
			if d := distance(typed, name); d < bestDistance {
				best, bestDistance = c.name, d
			}
		}
	}
	return best
}

// suggestSub is suggest for verbs, as in `keera filter lst`.
func suggestSub(name, typed string) string {
	c, ok := find(name)
	if !ok {
		return ""
	}
	best, bestDistance := "", 3
	for _, s := range c.subs {
		// A near miss on an alias suggests the verb itself.
		for _, spelling := range append([]string{s.name}, s.otherNames()...) {
			if d := distance(typed, spelling); d < bestDistance {
				best, bestDistance = s.name, d
			}
		}
	}
	return best
}

// distance is the Levenshtein distance.
func distance(a, b string) int {
	if a == b {
		return 0
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		copy(prev, cur)
	}
	return prev[len(b)]
}

// subAliases prints as "verb (alias, alias)".
func subAliases(c command) []string {
	out := make([]string, 0, len(c.subs))
	for _, s := range c.subs {
		if also := s.otherNames(); len(also) > 0 {
			out = append(out, s.name+" ("+strings.Join(also, ", ")+")")
		}
	}
	return out
}

// unknownSub names the nearest verb, or else lists them.
func unknownSub(name, typed string) error {
	c, ok := find(name)
	if !ok {
		return fmt.Errorf("unknown command: keera %s", name)
	}
	// No verb is a question about the command. Commands with a listing never
	// get here.
	if typed == "" {
		fmt.Print(helpText(nil, name, ""))
		return fmt.Errorf("%s needs a subcommand", name)
	}
	var verbs []string
	for _, s := range visibleSubs(c) {
		verbs = append(verbs, s.name)
	}
	msg := fmt.Sprintf("keera %s has no subcommand %q", name, typed)
	if near := suggestSub(name, typed); near != "" {
		msg += fmt.Sprintf("; did you mean 'keera %s %s'?", name, near)
	} else if len(verbs) > 0 {
		msg += fmt.Sprintf("; it has: %s", strings.Join(verbs, ", "))
	}
	return fmt.Errorf("%s\nRun 'keera help %s'", msg, name)
}

// helpCmd runs the command with --help, since its flags live on its FlagSet.
func helpCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Print(overview(style))
		return nil
	}
	name := args[0]
	if _, ok := find(name); !ok {
		if near := suggest(name); near != "" {
			return fmt.Errorf("no command %q; did you mean 'keera %s'?", name, near)
		}
		fmt.Fprint(os.Stderr, overview(styleErr))
		return fmt.Errorf("no command %q", name)
	}
	rest := append(slices.Clone(args[1:]), "--help")
	return Run(ctx, append([]string{name}, rest...))
}
