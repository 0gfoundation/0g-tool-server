# 0g-tool-server

Runs the tools of 0G Private Computer inside a TEE:

- **web search** redacts the query, sends it to Exa and returns the results;
- **web fetch** checks a link, has Exa read the page and returns its text;
- **file parsing** turns a PDF or a text file into text. No file is kept.

It sits behind the broker in the same CVM. It has no authentication and speaks
plain HTTP, so it must only be reachable from inside the CVM.

## Layout

| Path | What it is |
| --- | --- |
| `cmd/tool-server` | the service: configuration, start and shutdown |
| `cmd/file-parser` | turns PDFs into text, in a container of its own without a network; tool-server calls it over a Unix socket |
| `cmd/mockexa` | a stand-in for the Exa API, for tests only; never send it real queries |
| `internal/server` | HTTP interface, picking the tool by `tool`, errors and logging |
| `internal/tool` | what a tool is, and its errors |
| `internal/websearch` | the web search tool |
| `internal/webfetch` | the web fetch tool; `link.go` decides which links are allowed |
| `internal/fileparse` | the file parsing tool: checks the file, calls file-parser, counts the pages |
| `internal/pdftext` | runs poppler with limits; only for file-parser |
| `internal/pdfgen` | writes the PDFs that the tests use |
| `internal/exa` | Exa client: retries, timeouts, result clean-up; one file per Exa API |
| `internal/redact` | removes personal data and secrets from a query, finds keys in a link |
| `dev-machine` | integration test behind the real broker, on a Mac or a TDX machine |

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

`POST /tools/run` takes the name of the tool as `tool` and its `input`, and
answers with the same `tool`. A `tool` that is missing, null, empty or not a
string is a 400, a name that is not configured a 404. A request with `model`,
the field that named the tool before, is refused with a 400 even if it also has
`tool`: the broker and tool-server change together. `tool`, `input` and `model`
must be spelled exactly so.

### Web search

```json
{"tool": "web-search", "input": {"query": "latest stable Python release"}}
```

```json
{
  "tool": "web-search",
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
results and 0 without. There are at most 5 results. A longer `content` is cut
to 800 characters and a longer `title` to 1000, never inside a character. A
result whose `url` is longer than 2048 characters, the most web-fetch takes, is
left out rather than cut, since a cut link would lead elsewhere. Whitespace,
control and format characters, such as a zero-width space, are removed from both
ends of a `url`, and a result whose `url` is then empty is left out too; one
with a `url` but no `title` or `content` is kept. Characters inside a `url` are
not checked. No other result takes the place of one left out. When all are left
out, the answer has no results and 0 units.

### Web fetch

```json
{"tool": "web-fetch", "input": {"url": "https://example.com/", "max_chars": 20000}}
```

```json
{
  "tool": "web-fetch",
  "output": {"url": "https://example.com/", "title": "…", "text": "…", "truncated": false},
  "usage": {"units": 1}
}
```

`max_chars` is 1 to 100000 and may be left out (20000). `truncated` means that
the page has, or may have, more text. A page that cannot be opened or has no
text is not an error: the answer is a 200 with an empty `text`,
`"fetch_error": "page_unavailable"` and 0 units. On success `fetch_error` is
left out. It is not called `error`, because the gateway puts these fields at the
top of its answer, where a client may take any `error` for a failed request.

A link is refused, never changed. It must be `http` or `https` and at most 2048
characters. Refused are:

- a user name or password in the link;
- `localhost`, private and other non-public addresses, and names that only
  exist inside a network (`router`, `db.internal`). A public name that resolves
  to a private address is not noticed;
- a parameter named like a secret (`token=…`, `api_key=…`, `X-Amz-Signature=…`),
  in the query or the fragment. Without a `=` it is just a word: `#api-key` is
  fine;
- a key with a known prefix, anywhere in the link.

The last two and the user name are also found when escaped, up to 5 times over.

64 hex digits are fine: links to transactions have them.

### File parsing

`file_data` is standard base64:

```json
{"tool": "file-parse", "input": {"filename": "report.pdf", "file_data": "JVBERi0…"}}
```

```json
{"tool": "file-parse", "output": {"text": "…", "pages": 12, "truncated": false}, "usage": {"units": 12}}
```

- A file is at most 7 MiB, its name 1 to 255 characters. The content decides
  what it is, not the name: a PDF starts with `%PDF`, and text is valid UTF-8
  without NUL. A text file has 1 page and costs 1 unit.
- The first 200 pages of a PDF are read, and at most 200,000 bytes of text are
  returned. `pages` is the number of pages that the file says it has.
  `truncated` says that something was left out, or that a page is missing in the
  file. There is no sign of two kinds of damage: a page whose content is damaged
  can come out blank, and pages beyond the number that the file says are not
  read.
- `units` counts the pages from the first to the last one with text in the
  answer, blank ones in between included. Blank pages at the start and at the
  end are neither returned nor counted.
- A PDF that needs a password to be opened is refused. One that only restricts
  printing or copying is read.

### Errors

Errors are `{"error": {"message": "…", "type": "…", "code": "…"}}`:

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `invalid_tool_input` | malformed request (including one whose `tool` is missing, null, empty or not a string, or with `model`), query length, a refused link, a file that is too large, or a query or link Exa refuses (such as prohibited content) |
| 400 | `query_empty_after_redaction` | nothing left to search for |
| 400 | `unsupported_file_type` | neither a PDF nor UTF-8 text |
| 400 | `file_parse_failed` | the PDF is damaged (or its title or version holds a line that looks like a page count), encrypted, has no text (a scan), needs too much memory, or takes over 30 seconds |
| 404 | `unknown_tool` | unknown `tool` |
| 429 | `tool_busy` | no turn within 5 seconds: too many files or large requests are running |
| 502 | `tool_backend_failed` | Exa or file-parser failed or timed out |

## Configuration

| Variable | Default | |
| --- | --- | --- |
| `EXA_API_KEY` | none, required | never put it in an image, a log or this repository |
| `EXA_BASE_URL` | `https://api.exa.ai` | point it at `mockexa` in tests |
| `FILE_PARSER_SOCKET` | `/run/file-parser/file-parser.sock` | the Unix socket of file-parser; without a file-parser, only file parsing fails |
| `LISTEN_ADDR` | `:8080` | |

file-parser has only `FILE_PARSER_SOCKET`, with the same default.

On shutdown the server waits for its slowest tool (`MaxDuration`) plus one
second. The container needs a stop timeout above that: with file parsing, which
can take 37 seconds, `stop_grace_period: 40s` in compose. The same goes for
file-parser.

A request above 1 MiB, or of unknown size (chunked), needs one of four slots, so
that large files cannot use up the memory. It gets a 429 if none is free within 5
seconds. A PDF may have to wait for file-parser as well, but for no more than 5
seconds in all.

### Running file-parser

The files are untrusted, and a bug in poppler could let one take over the
container. So it gets no network at all, and little else. tool-server reaches it
over a Unix socket in a volume that both share:

```yaml
services:
  tool-server:
    volumes: ["parser-socket:/run/file-parser:ro"]
    stop_grace_period: 40s
  file-parser:
    image: …
    network_mode: none
    volumes: ["parser-socket:/run/file-parser"]
    user: "65532:65532"
    read_only: true
    tmpfs: ["/tmp:size=64m,mode=1777,noexec,nosuid,nodev"]
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    cpu_period: 100000
    cpu_quota: 200000
    mem_limit: 2304m
    memswap_limit: 2304m
    pids_limit: 64
    stop_grace_period: 40s
volumes:
  parser-socket:
    driver_opts:
      type: tmpfs
      device: tmpfs
      o: size=64k,mode=0700,uid=65532,gid=65532,noexec,nosuid,nodev
```

- Both containers run as user 65532, which the options of the volume make its
  owner: a plain volume belongs to root. The volume is in memory and too small
  for files. Only the socket belongs there.
- The containers can start and restart in any order. file-parser replaces a
  socket that is left from an earlier run. While it is down, PDFs get a 502 and
  everything else works.
- This keeps a file that takes over file-parser away from every network and from
  tool-server's own data. It could still read other PDFs while they are parsed,
  put false text and page counts into answers, among them the text of others,
  and block the socket's path. If you suspect that, take both containers down
  and up again: restarting file-parser alone does not empty the volume.
- The CPU limit is 2 cores. `cpus: 2` says the same but does not start on
  dstack, where dockerd believes that there is only one core.
- `/tmp` must be a tmpfs: files are written there while they are read. It holds
  four files of 7 MiB.
- The memory is four poppler processes of at most 512 MiB each, the files and
  the service itself. `memswap_limit` keeps content from being swapped to disk.

`POST /parse` takes the bytes of a PDF and answers
`{"text": "…", "pages": 12, "cut": false}`, with a form feed after each page.
`cut` is set above 512 KiB of text or if a page is missing. Errors are
`{"error": "<reason>"}`: 422 for `unreadable`, `crashed` (mostly for lack of
memory), `no_text` and `timeout`, 413 `too_large`, 503 `busy` after 5 seconds
without a free slot (there are four), 500 `internal`. The header `Max-Wait-Ms`
shortens the 5 seconds. `GET /healthz` answers `ok`.

poppler is 25.12.0, from Alpine 3.25; the versions are pinned in `Dockerfile`.

## Images

Each push to `main` publishes `ghcr.io/0gfoundation/0g-tool-server/tool-server`
and `ghcr.io/0gfoundation/0g-tool-server/file-parser` for its last commit, each
tagged with the full commit hash, once `test` and `image` pass. Deploy both from
the same commit. The packages are meant to be private. To pull them, a machine
needs a classic personal access token with only the `read:packages` scope, from
an account that can read this repository; GHCR does not accept fine-grained
tokens.

Deploy by digest, never by tag. Take the digests from the summaries of the two
`publish` jobs, `publish (tool-server)` and `publish (file-parser)`, in a run on
`main` for the commit you want: a tag or a label does not prove where an image
came from. If one of them failed, run it again; never pair images of different
commits. GitHub deletes runs after about 90 days, so record the commit, the
digests and the link to the run with the deployment. Running a job again gives
the same commit a new digest and moves the tag, so do not clean up untagged
versions while one may be deployed.

## Development

```sh
go test -race ./...
go test -run '^$' -fuzz '^FuzzRedact$' -fuzztime 45s ./internal/redact
go test -run '^$' -fuzz '^FuzzAdjacentNumbers$' -fuzztime 45s ./internal/redact

docker build --platform linux/amd64 --target tool-server -t tool-server .
docker build --platform linux/amd64 --target file-parser -t file-parser .
docker build --platform linux/amd64 --target mockexa -t mockexa .
```

The tests of `internal/pdftext` and `cmd/file-parser` need poppler and are
skipped without it. To run them in the image, without network access:

```sh
./test-file-parser.sh
```

## Rules to keep

- Queries, links, pages, results, URLs, file names, file contents and upstream
  replies never go into logs or error messages. Logs hold the tool name,
  status, error code, a fixed-text reason, duration, units and the type and
  count of redactions.
- Redaction reduces leaks; it does not catch everything. Do not describe it as
  complete.
