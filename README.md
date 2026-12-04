# Keera Gateway - one endpoint for every AI request

[keera.ch](https://keera.ch) · [Documentation](https://docs.keera.ch)

One static Go binary in front of every model you run yourself and every one you
license. You decide who may use which model, and how. It runs in your own
infrastructure or in a Swiss data centre, and nothing leaves that you did not
allow.

The gateway is one half of Keera, the AI stack run in Switzerland. The other
half is **Keera Engine**: open-weight coding models served on vLLM, on your own
GPUs or on Swiss ones.

![The control panel's live map: what the gateway is connected to, and the requests as they are written.](https://docs.keera.ch/assets/images/live-map.webp)

Every tool that calls a model uses the same address:

```
   Your tools              Keera Gateway                Models
┌───────────────┐      ┌────────────────────┐      ┌────────────────┐
│ Claude Code   │      │ 1 Identify the key │      │ Keera Engine   │
│ Codex         │─────▶│ 2 Apply guardrails │─────▶│ Hosted models  │
│ Internal apps │      │ 3 Filter secrets   │      │ MCP servers    │
│ OpenAI SDKs   │      │ 4 Route and log    │      │                │
└───────────────┘      └────────────────────┘      └────────────────┘
```

It speaks the OpenAI, Anthropic Messages and Responses APIs, as well as
embeddings, reranking and transcription. Requests to Anthropic or OpenAI keep
their own API, so prompt caching and reasoning keep working.
[The API](https://docs.keera.ch/use/api/)

## What it does

- **Guardrails, budgets and rate limits** on an organisation, a project or a
  key. A level can narrow what it inherits, never widen it.
  [Concepts](https://docs.keera.ch/get-started/concepts/#organisations-projects-and-keys)
- **Aliases** like `keera-speed`, so you can swap the model behind one without
  developers changing anything.
  [Models](https://docs.keera.ch/manage/models/#the-alias)
- **Filters** take credentials, client names or an IBAN out of a request, or
  refuse it. They can run in shadow first.
  [Filters](https://docs.keera.ch/manage/filters/)
- **Routers** chain filters, budgets and route steps: small tasks to a local
  model, heavy reasoning to a large one.
  [Routers](https://docs.keera.ch/manage/routers/)
- **MCP servers** with the same guardrails, filters and log as models.
  [MCP servers](https://docs.keera.ch/manage/mcp/)
- **Hosted models**, and Claude Team or Enterprise plans for Claude Code, under
  the same controls.
  [Hosted models](https://docs.keera.ch/manage/models/#add-a-hosted-model) ·
  [Claude plans](https://docs.keera.ch/operate/claude-plans/)
- **Billing** at the provider's list price, monthly or prepaid by card.
  [Billing](https://docs.keera.ch/manage/billing/)
- **A control panel** with the live map, the request log and each developer's
  own view. `keera usage` and friends show the same reports in a terminal.

## Run it

```sh
cd compose
cp .env.example .env    # then set KEERA_OPERATOR_KEY and KEERA_SECRET_KEY
podman compose up -d --build
```

That runs the gateway, Postgres, a CPU model and a decision model on one host.
See [compose/README.md](compose/README.md) for the GPU tier,
[First run](https://docs.keera.ch/operate/install/#first-run) for a first key,
and `keera doctor` when something is wrong.

## Connect your editor

The `keera` command is on every
[release](https://github.com/bespinian/keera-gateway/releases) for Linux, macOS
and Windows.

```sh
keera login --url https://keera.example.ch
keera connect claude-code   # gives this machine a key and sets up Claude Code
keera connect               # the other clients it can set up
```

## Contributing

Issues and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md)
first: every pull request must agree to the Contributor Licence Agreement in it.

## Licence

Keera is source-available under the [Keera Community Licence
v1.0](LICENSE). Anybody may read, modify and redistribute the source code. It
may be run for personal non-commercial use, by non-profit organisations, and by
anybody for development, testing, evaluation and research.

Production use by a for-profit or public sector organisation, and running Keera
as a hosted service, need a commercial agreement with
[bespinian GmbH](https://bespinian.io/en/contact/#form).
