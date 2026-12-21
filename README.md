# 0g-tool-server

Runs the tools of 0G Private Computer inside a TEE. The first one is web
search: it redacts the query, sends it to Exa and returns the results.

It sits behind the broker in the same CVM. It has no authentication and speaks
plain HTTP, so it must only be reachable from inside the CVM.

## Layout

| Path | What it is |
| --- | --- |
| `cmd/tool-server` | the service: configuration, start and shutdown |
| `cmd/mockexa` | a stand-in for the Exa API, for tests only; never send it real queries |
| `internal/server` | HTTP interface, picking the tool by `model`, errors and logging |
| `internal/tool` | what a tool is, and its errors |
| `internal/websearch` | the web search tool |
| `internal/exa` | Exa client: retries, timeouts, result clean-up |
| `internal/redact` | removes personal data and secrets from a query |

To add a tool, write a package that implements `tool.Tool` and add it to the
list in `cmd/tool-server`. Tools do not import each other.

Inside `internal/redact`:

| File | What it is |
| --- | --- |
| `redact.go` | `Redact`, the list of rules and the pass that applies them |
| `reading.go` | chooses between two readings when adjacent numbers compete for digits |
| `normalize.go`, `scan.go` | helpers shared by the rules |
| `secrets.go`, `passwords.go`, `hex_secrets.go`, `mnemonic.go` | keys, passwords, seed phrases |
| `email.go`, `id_card.go`, `phone.go`, `private_ip.go` | one file per kind of item |

## Interface

`GET /healthz` answers `ok`.

`POST /tools/run`:

```json
{"model": "web-search", "input": {"query": "latest stable Python release"}}
```

```json
{
  "model": "web-search",
  "output": {
    "sent_query": "latest stable Python release",
    "redactions": [],
    "results": [{"title": "…", "url": "…", "content": "…", "published_date": "2026-09-30"}]
  },
  "usage": {"units": 1}
}
```

The query is 1 to 400 characters. `sent_query` is what Exa received, and
`redactions` lists the type and count of what was removed. `units` is 1 with
results and 0 without.

Errors are `{"error": {"message": "…", "type": "…", "code": "…"}}`:

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `invalid_tool_input` | malformed request, query length, or a query Exa refuses (such as prohibited content) |
| 400 | `query_empty_after_redaction` | nothing left to search for |
| 404 | `unknown_tool` | unknown `model` |
| 502 | `tool_backend_failed` | Exa failed or timed out |

## Configuration

| Variable | Default | |
| --- | --- | --- |
| `EXA_API_KEY` | none, required | never put it in an image, a log or this repository |
| `EXA_BASE_URL` | `https://api.exa.ai` | point it at `mockexa` in tests |
| `LISTEN_ADDR` | `:8080` | |

On shutdown the server waits for its slowest tool (`MaxDuration`) plus one
second. The container needs a stop timeout above that: with web search, which
can take 17 seconds, `stop_grace_period: 20s` in compose.

## Development

```sh
go test -race ./...
go test -run '^$' -fuzz '^FuzzRedact$' -fuzztime 45s ./internal/redact
go test -run '^$' -fuzz '^FuzzAdjacentNumbers$' -fuzztime 45s ./internal/redact

docker build --platform linux/amd64 --target tool-server -t tool-server .
docker build --platform linux/amd64 --target mockexa -t mockexa .
```

## Rules to keep

- Queries, results, URLs and upstream replies never go into logs or error
  messages. Logs hold the tool name, status, error code, a fixed-text
  reason, duration, units and the type and count of redactions.
- Redaction reduces leaks; it does not catch everything. Do not describe it as
  complete.
