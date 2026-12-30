# 0g-tool-server

Runs the tools of 0G Private Computer inside a TEE:

- **web search** redacts the query, sends it to Exa and returns the results;
- **web fetch** checks a link, has Exa read the page and returns its text;
- **file parsing** turns a PDF or a text file into text. No file is kept.

tool-server sits behind the broker, or behind tool-shell (below), in the same CVM.
It has no authentication and speaks plain HTTP, so it must only be reachable
from inside the CVM.

## Layout

| Path | What it is |
| --- | --- |
| `cmd/tool-server` | the service: configuration, start and shutdown |
| `cmd/shell` | tool-shell, the only way in from outside: opens sealed calls, seals and signs the results |
| `cmd/file-parser` | turns PDFs into text, in a container of its own without a network; tool-server calls it over a Unix socket |
| `cmd/mockexa` | a stand-in for the Exa API, for tests only; never send it real queries |
| `internal/shell` | HTTP interface of tool-shell, and the signatures it keeps |
| `internal/tee` | the keys of tool-shell and its quote, from dstack; `teetest` is a false dstack for tests |
| `internal/server` | HTTP interface of tool-server, picking the tool by `tool`, errors and logging |
| `internal/tool` | what a tool is, and its errors |
| `internal/websearch` | the web search tool |
| `internal/webfetch` | the web fetch tool; `link.go` decides which links are allowed |
| `internal/fileparse` | the file parsing tool: checks the file, calls file-parser, counts the pages |
| `internal/pdftext` | runs poppler with limits; `scans.go` draws the pages without text; only for file-parser |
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
| `wallet.go` | private keys of wallets, told from addresses and signatures by a checksum or their public key |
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
- a parameter named like a secret (`token=…`, `api_key=…`, `otp=…`),
  in the query or the fragment. Without a `=` it is just a word: `#api-key` is
  fine;
- a parameter `key`, `sid` or `sess`, or one whose name ends in `code`,
  `ticket`, `session`, `sessionid`, `sessid` or `sessionkey`, unless its value is
  plain. Plain is words of letters (`AccessDenied`, but not `aBcD…`) and numbers,
  each of at most 24 characters (`ticket=INFRA-12345`), or at most 10 letters,
  digits and separators in any mix. For `key` it is words only, 24 characters in
  all (`key=c-major`). So some secrets are not noticed: a short code sent to a
  person (`code=123456`), a password made of words (`key=letmein`), random
  letters all in one case. And some ordinary values are refused, such as
  `code=US0378331005` and `code=GraphQLError`;
- a key with a known prefix or the private key of a wallet, anywhere in the
  link; a link that is itself a secret, such as a Slack webhook.

The last three and the user name are also found when escaped, up to 5 times over.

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
- A caller that can read pictures adds `"ocr_pages": 10` to `input`: how many
  scanned pages it wants, at most 10. See below.
- `units` counts the pages from the first to the last one with text in the
  answer, blank ones in between included. Blank pages at the start and at the
  end are neither returned nor counted.
- A PDF that needs a password to be opened is refused. One that only restricts
  printing or copying is read.

#### Scanned pages

With `ocr_pages`, the output of a PDF is its pages instead of one text:

```json
{"pages": 12, "truncated": false, "parts": [
  {"page": 1, "text": "…"},
  {"page": 2, "text": "2", "image": "<base64 JPEG>"},
  {"page": 5, "missing": "limit"}
]}
```

- A page is a scan if it has no text, if over 30% of its characters have no
  meaning (broken fonts), or if it has fewer than 20 and its pictures together
  take at least 20 square inches or half of the page. `image` is the page in
  gray, 1280 pixels on its longer side (1281 for some square pages). `text` is
  then the little that the page has as text, if it has a meaning. Pages without
  text get their picture first.
- `missing` stands for a picture. `limit`: there are more scans than `ocr_pages`,
  or their pictures take more than 3.5 MiB. With `ocr_pages` 0, which only asks
  which pages are scans, it is always that. `too_large`: one takes more than
  1 MiB. `failed`: it could not be drawn, or not in time, it is over 6.4 times
  as long as wide, or it has a picture and still came out blank.
- Blank pages are left out, but not if they have pictures of a square inch or
  more: poppler does not say when it cannot decode one, so a white scan is
  `failed` as well. If it takes over 5 seconds to find out which pages are blank
  among those that get no picture, the rest are listed as `limit`.
- `truncated` is also true if only blank pages follow the last text that fits.
- Not every loss can be seen. If a picture cannot be decoded but something else
  on the page is visible, such as its number, `image` shows only that. A page with
  a few words is taken for text if its other content is smaller pictures, such as
  the two sides of an identity card on a sheet, or outlines or a pattern. Text in
  a font that is neither in the file nor in the image is not in the picture,
  because the image has no fonts; if all of a page looks blank for that reason,
  its text is returned as it is. A page is left out as blank if all it shows is
  within some 3% of the shade of its background, or if poppler draws nothing and
  lists no picture, as for one with an unknown color space or for drawings nested
  very deeply. Garbled text that is mostly ordinary symbols is taken for text.
- If the file lacks pages, none of its pages is drawn: it is not certain which is
  which. That is not noticed if it also has more than 512 KiB of text.
- `units` counts only the pages that come as text alone. It is 0 for a file of
  scans, also for the few words on them and for those that are `missing`.
- A text file is answered as without `ocr_pages`.

### Errors

Errors are `{"error": {"message": "…", "type": "…", "code": "…"}}`:

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `invalid_tool_input` | malformed request (including one whose `tool` is missing, null, empty or not a string, or with `model`), query length, a refused link, a file that is too large, or a query or link Exa refuses (such as prohibited content) |
| 400 | `query_empty_after_redaction` | nothing left to search for |
| 400 | `unsupported_file_type` | neither a PDF nor UTF-8 text |
| 400 | `file_parse_failed` | the PDF is damaged (or its title or version holds a line that looks like a page count), encrypted, has no text (with `ocr_pages`: and no scan that can be drawn), needs too much memory, or takes over 30 seconds |
| 404 | `unknown_tool` | unknown `tool` |
| 429 | `tool_busy` | no turn within 5 seconds: too many files or large requests are running |
| 502 | `tool_backend_failed` | Exa or file-parser failed or timed out |

## tool-shell

`cmd/shell` listens on port 3080 and is what the router and the gateway talk to.
It is plain HTTP: the TLS of the platform ends in front of it, so what must stay
secret is sealed (0g-pc's SPEC §7.8).

| Endpoint | Token | |
| --- | --- | --- |
| `POST /v1/tools/run` | yes | a sealed call; the answer is sealed, and `ZG-Res-Key` names its signature |
| `GET /v1/tools` | yes | the tools, `{"tools": [{"tool": "web-search"}]}`; a 502 if tool-server is down |
| `GET /v1/quote` | no | the TDX quote over the keys, made once at the start; signed in `ZG-Quote-Signature` |
| `GET /v1/signature/{key}`, `GET /v1/proxy/signature/{key}` | no | the signature of an answer, for 10 minutes |

The token is `Authorization: Bearer …`, one for the router of each environment.
Both allow the same; the log says `staging` or `mainnet` for each call. Any other
path or method is a 404. Only web search is offered.

- It reads two variables, `TOOL_TOKEN_STAGING` and `TOOL_TOKEN_MAINNET`, each of
  at least 32 bytes and not the same. It needs dstack's socket at
  `/var/run/dstack.sock`, and tool-server at `http://tool-server:8080`. It does
  not start without both tokens or a complete quote, for which the app needs
  `public_tcbinfo`.
- The signing key comes from dstack and stays the same for an app. The
  encryption key is new at each start: a call sealed to an old one gets a 409,
  and the gateway seals it again. A restart loses the signatures.
- At most 20 calls run at once and 10000 signatures are kept. A call beyond
  either gets a 429 before its tool runs; no signature is dropped to make room.
- A request is at most 64 KiB and has 5 seconds, and what 1 MiB/s adds, to
  arrive. tool-server has 50 seconds and at most 700 KiB for the result.
- To stop, it waits up to 20 seconds for running calls, so give it more:
  `stop_grace_period: 25s`. It takes no new connections meanwhile, so the
  signatures of these calls, and of those just answered, may not be fetched any
  more. The router then does not charge, but a call that it has already charged
  can fail in the gateway. Turn the tools off in the router before a planned
  restart.

Errors look like those of tool-server, with these codes. Only a wrong token
differs: a 401 with `{"error": "unauthorized"}`.

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `encryption_required` | not sealed, without `_bind`, or cannot be opened |
| 400 | `invalid_tool_input` | no tool name, too large, too many members, or tool-server says so |
| 400 | `query_empty_after_redaction` | tool-server says so |
| 404 | `unknown_tool` | not offered |
| 404 | `not_found` | no such path or signature |
| 408 | `request_timeout` | the body took too long |
| 409 | `e2ee_key_mismatch` | sealed to an old key; the message starts with the code |
| 429 | `tool_busy` | too many calls or signatures, or tool-server is busy |
| 502 | `tool_backend_failed` | tool-server failed, took too long or gave an invalid result |

## Configuration

This is about tool-server and file-parser; for tool-shell see above.

| Variable | Default | |
| --- | --- | --- |
| `EXA_API_KEY` | none, required | never put it in an image, a log or this repository |
| `FILE_PARSER_SOCKET` | `/run/file-parser/file-parser.sock` | the Unix socket of file-parser; without a file-parser, only file parsing fails |

No variable changes where queries go. tool-server listens on port 8080 and sends
queries and links to `https://api.exa.ai` only, directly even if `HTTPS_PROXY`
is set. It accepts only a certificate that leads to a root in the image's
`/etc/ssl/certs/ca-certificates.crt`, whatever `SSL_CERT_FILE` and
`SSL_CERT_DIR` say, and does not start without that file. So outside the image
it may not start; on a Mac it does not.

For tests there is another build, with the tag `mockexa` (image target
`tool-server-mockexa`). It reads `EXA_BASE_URL` (default `http://mockexa:8080`)
and `LISTEN_ADDR` (default `:8080`), and refuses an `https` address, the only
kind the real Exa should get. It is never published. Do not deploy it.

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
shortens the 5 seconds. With the header `Max-Scans` (0 to 10) the answer also
has `"scans": [{"page": 2, "jpeg": "…"}, {"page": 5, "missing": "limit"}]`, with
`"garbled": true` for a page whose text has no meaning, and `"checked"`, the
number of pages that were looked at; `no_text` then means that there is nothing
to read as a picture either.
`GET /healthz` answers `ok`.

poppler is 25.12.0, from Alpine 3.25; the versions are pinned in `Dockerfile`.

## Images

Each push to `main` publishes `tool-server`, `tool-shell` and `file-parser`, all
under `ghcr.io/0gfoundation/0g-tool-server/`, for its last commit, each tagged
with the full commit hash, once `test` and `image` pass. Deploy those that you
use from the same commit. The packages are public; that of a new image is private
at first, until an admin of the package changes it on GitHub.

Deploy by digest, never by tag. Take the digests from the summaries of the
`publish` jobs, such as `publish (tool-server)`, in a run on `main` for the
commit you want: a tag or a label does not prove where an image came from. The
attestation that GitHub signs for each image does (images from before it was
added have none). Check each image that you deploy, with `gh` 2.68 or later and
logged in to GitHub:

```
gh attestation verify oci://ghcr.io/0gfoundation/0g-tool-server/tool-server@sha256:… \
  --repo 0gfoundation/0g-tool-server --source-ref refs/heads/main --source-digest <full commit hash>
```

Do not leave out the last two options: without them, an image built on any
branch of this repository passes.

If one of these jobs failed, run it again; never pair images of different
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
docker build --platform linux/amd64 --target tool-shell -t tool-shell .
docker build --platform linux/amd64 --target file-parser -t file-parser .
docker build --platform linux/amd64 --target mockexa -t mockexa .
docker build --platform linux/amd64 --target tool-server-mockexa -t tool-server-mockexa .
```

The tests of `internal/pdftext` and `cmd/file-parser` need poppler and are
skipped without it. To run them in the image, without network access:

```sh
./test-file-parser.sh
```

To check in the production image that no variable changes where queries go, also
without network access:

```sh
./test-image.sh
```

To check that the image of tool-shell runs tool-shell, with a false dstack:

```sh
./test-shell-image.sh
```

To check tool-shell against the code of the gateway and the router, with clones
of their repositories (not in CI, since the router's is private):

```sh
GATEWAY_REPO=… ROUTER_REPO=… ./test-peers.sh
```

## Rules to keep

- Queries, links, pages, results, URLs, file names, file contents and upstream
  replies never go into logs or error messages. Logs hold the tool name,
  the environment of the caller, status, error code, a fixed-text reason,
  duration, units and the type and count of redactions.
- Redaction reduces leaks; it does not catch everything. Do not describe it as
  complete.
