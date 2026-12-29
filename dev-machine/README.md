# Integration test on a TDX machine

Runs tool-server and file-parser behind the real broker, in one Docker Compose
stack: a local hardhat chain, MySQL, the broker with all three tools, the two
servers and optionally `mockexa`. A test
client talks to the broker directly. There is no router or billing; on the dev
machine a second round adds the gateway (below).

The same scripts run on a Mac, with the broker's mock TEE, and on a TDX dev
machine (dstack), with the real one. Everything here is a test credential: the
wallet keys are hardhat's published ones, and nothing touches a real chain.

## Build

The broker and the 0G PC protocol come out of their repositories at the
commits pinned in `build.sh`, the contract at the commit the broker pins as its
submodule; tool-server is the commit checked out here.
Uncommitted changes to it are not built; the client and the Dockerfiles here are
used as they are, and the client compiles `internal/pdfgen` from this checkout. It needs Go 1.27 (or an older Go allowed to
download it) and a Docker whose `docker save` has `--platform`; the stack needs
Compose 2.24 and, on its first start, the internet for the Solidity compiler.

The protocol is pinned at 53065b1, on 0g-pc-e2ee's main, and the broker at
9ee93c22, which pins the same protocol. The broker builds with the protocol it
pins itself: one that pins an earlier protocol fails `accept`'s three cases of a
repeated `_e2ee` member. Until #819 is merged, the broker's commit is only on its
branch: pin the merged commit afterwards.

CI does not build `client/`, whose dependencies are private: build it here after
changing it.

```sh
export BROKER_REPO=...    # clone of 0g-serving-broker
export PROTOCOL_REPO=...  # clone of 0g-pc-e2ee
export CONTRACT_REPO=...  # clone of 0g-serving-contract
./build.sh                # TOOL=<commit> builds another tool-server, if it has the image target tool-server-mockexa
# for the round with the gateway, also:
export GATEWAY_REPO=...   # clone of 0g-pc-e2ee with both gateway commits
GATEWAY=<commit> GATEWAY_BASE=<main commit> ./build.sh
```

`GATEWAY` is the gateway under test; `GATEWAY_BASE` is the commit of main that
its branch left from, which it is compared with. `GATEWAY` must turn the tools
on by name (`tool:web_search`), and `*` must turn none on; the candidate
`13b77f7` does neither, so it cannot be the one under test. `gwcompare` comes
from its image too, so its case names and its list of expected differences are
the ones the compare passes use. Its `mockupstream` must follow
`MOCKTOOL` lines on plaintext rounds, streamed or not, as the model broker hands
it plaintext. Without `GATEWAY_REPO` the gateway images are not rebuilt.

## On a Mac, mock TEE

```sh
./ctl.sh up mock
./ctl.sh client accept             # acceptance cases
./ctl.sh client bench -n 50        # latency of every tool
./ctl.sh isolation                 # file-parser: no network; stopped; restarts
./ctl.sh client slow               # slow uploads: one just within the broker's limit, one past it (408)
./ctl.sh load                      # 0 to 24 large files at once, about 3 minutes
# The broker with a Go memory limit: down, then BROKER_GOMEMLIMIT=700MiB ./ctl.sh up mock
./ctl.sh client crowd -calls 30    # more searches and pages at once than the broker takes (also -calls 40)
./ctl.sh wide                      # 8 MB sealed requests the broker must refuse undecoded
./ctl.sh edge                      # the broker's edges (below), about 8 minutes
./ctl.sh edge-nginx                # the same broker behind its own nginx.tool.conf
./ctl.sh scan 13800138000 555-2671 '4111 1111' 192.168.77.13
./ctl.sh down
# monitor.enable off: the attribution must not change
./ctl.sh up mock monitor-off; ./ctl.sh edge; ./ctl.sh scan ...; ./ctl.sh down
```

`edge` checks the tool broker's edges (broker 9b58f3a7 or later):
- the refusals that come before the body is read, sent over 10 s and answered
  within 2 s: an Authorization over 8 KiB, one that does not parse, a caller
  outside the whitelist (403, even with a bad signature, or a 12 MB body), the
  whitelisted address with a signature not its key's (400);
- a small body that stalls: 408 at about 5 s;
- the routes of other service types (`/v1/async`, `/v1/lora`): gin's own 404;
- a result with Content-Length; tool-server's error codes with the broker's own
  words; who is blamed (`ZG-Failure-Source`) for 404, 502 and 429;
- with the usage table locked for 75 s: 30 searches in a row, more than the
  broker's 20 places, get no 429 (a call waiting for its usage row must not
  keep its place); then 10 searches on new connections and 10 on one
  connection must each answer within 2 s. Unlocked, `hourly_usage_stat` must
  count every search tool-server ran once, no more and no less (the broker sums usage in
  memory and writes it every 5 s); the write that waited over 30 s must be
  logged as stalled and as ended, and, with monitor on,
  `broker_tool_usage_write_failures_total{outcome="stalled"}` must rise.
  `/metrics` is read with a public test key's token (`client usage-metrics`;
  config.yaml names its address as `monitor.metricsReader`);
- tool-server paused: a call ends at 50 s with 502, and a caller that hangs up
  is logged once, with no 'context canceled' line (the 50 s is also
  config.yaml's providerHttp timeout, as deployed, so this checks what a caller
  gets, not which bound gave it);
- the broker's open connections to tool-server, counted in its network
  namespace: some just after a search, none 35 s later (its 30 s idle limit);
  then searches after 35 s, 65 s and 95 s idle still answer;
- last, the broker stopped as a deploy stops it (`docker stop`: SIGTERM, and
  SIGKILL at its 40 s grace) right after a search: shutdown must write the
  usage it has not written yet. MySQL's general log must show no write to
  `hourly_usage_stat` from the search until this stop's "Shutting down server"
  line (less 50 ms, as that line's timestamp is taken a little late), and one
  from then on; a periodic write before is tried again, at most 5 times. The
  broker must exit 0; every search is counted once; no line about usage
  dropped. The same container is started again, so the logs scan reads are
  kept; `edge-nginx` recreates `nginx-tool`, which resolves the broker once.

One run covers the monitor state that is up, and prints it: run it after `up
mock` and after `up mock monitor-off`. `edge-nginx` starts the `nginx-tool`
service (profile `nginx`, the broker commit's `nginx.tool.conf`, which build.sh
copies; brokers before 72f1d720 have none). From `client-outside`, on a network
the conf treats as outside (10.250.0.0/24), the public routes answer
(`/v1/tools`, `/v1/e2ee/pubkey`, `/v1/quote`, and `/v1/proxy` reaches the
broker) and other paths and `/stub_status` get nginx's 403; `/stub_status`
answers inside nginx's own container; from inside, a search, a 12 MB request
and the locked-table case above go through it (its searches only: MySQL is read in
its container and `/metrics` from the broker directly).

`accept` puts a random marker in the queries, links, file names and files it
sends, except the few whose content is the point of the case, and records it. The
content of `bench` and `load` has no marker. `scan` searches every log, MySQL, the files the containers left and
file-parser's `/tmp` for the markers, the first result URL of each `client
search` and the words given, and fails on any hit. Run it before `down`: logs go with
their containers. For the same reason `up` refuses once the client has run.

The broker serves a tool only to its whitelist, here the test client's account.
`accept` also calls it as an account outside the whitelist, with no funds: it must
get 403 `tool_caller_not_allowed` (`ZG-Failure-Source: client`), nothing may reach
tool-server or mockexa, and afterwards `ctl.sh` checks MySQL: no row in the
per-user tables, none not whitelisted in `hourly_usage_stat`, and that account's
address nowhere. Not covered here: that a tool broker with the whitelist off or
empty refuses to start; the broker's config unit tests cover it.

`accept` also sends eight secrets made up for each run: a WIF key, an xprv key,
a Solana key as base58 and as a list of 64 numbers, 64 hex digits split three
ways, and an `Authorization: Basic` login. Each must reach mockexa with the
marker kept and no piece of the key left (every piece of 12 characters, 8 hex
digits or 8 numbers), and the tool server must report exactly one redaction of
the expected type. A key cannot carry the marker, so one piece of each is
recorded as a marker too and `scan` looks for it.

`accept` also covers scanned pages (`ocr_pages`): which pages come as text and
which as pictures, that the pictures are gray, 1280 pixels on the longer side and
of the right kind of page (a line, or more), the units, that no page is lost when
four files are read at once, and that over 3 MiB of pictures make it back through
the broker. Two pictures of the same kind that change places are not noticed. The
case of four files needs a machine that draws a page within 5 seconds and reads
the files within 30, and a search meanwhile must take under 2: on a slower one it
fails, with pages that are `failed` or files refused. The files are generated; no
model reads the pictures, so how well real scans can be read is not covered.
Pictures do not hold the marker: for `scan` a piece of one is recorded, as base64.
A picture left somewhere as a plain JPEG is not found.

`load` keeps large files in flight and sends a search and a page every 200 ms. It
counts the answers of each tool, and the memory of the three services. On the
broker a file (a body over 1 MiB) takes one of 8 places for files, and other
calls one of 20 shared places (a smaller file holds one of each); a full broker answers `429 tool_busy`, as does a
tool server that had no slot for a file within 5 seconds. Fetching a signature
takes no place: `200, signature 503` is a call that ran but whose signature was
refused, and fails the run. A `429 tool_busy` to a search or a page while files
are in flight is reported as `GOAL MISSED`, and `load` goes on to the next level
before it fails: the cap on files is meant to prevent it. Any other answer but
200 (a 503 too) fails the run at once. The latency is that of the call alone, and replies are not opened. Latency
and memory only mean something on the dev machine, and there the client uses the
same CPUs. A refused file is sent again after a second, so then fewer than N are
in flight.

`wide` sends sealed searches with 8 MB added that the broker must refuse without
decoding the bulk: some 700,000 top-level members (refused for the count, past
16384, without decoding them) and a `sealed_fields` of some 2.8 million empty
names (refused for the 16 KiB outside the ciphertext, without decoding the
names). Each kind is sent five times on its own, on a broker just restarted
(three restarts: run nothing else meanwhile), while the broker's memory is
sampled. Its median time to the answer must
be within twice that of a baseline of the same size (one string member, refused
for its size) plus 100 ms, and the broker must hold at most 50 MiB more than
before. Both limits are this suite's choice; a broker that decoded these requests
would hold many times their size. The time of `sealed_fields` is only reported:
refusing it takes time in step with the number of names, a known issue
(contract 3.2), and it can be over the limit; its memory is still checked. `accept` checks the exact refusals at the
boundary (16384 members: refused for the size; 16385, also with one name
repeated: for the count), that a body that is not an object is still
`encryption_required` past the count, and that an `_e2ee` repeating a member
(`unbound_fields` with a second `[null]`, `ciphertext` with a second `null`,
`sealed_fields` with a second `[null]`) is refused before anything is opened,
for that reason (protocol 53065b1). A broker on an earlier protocol runs the
request with the repeated ciphertext, and refuses the other two only because
they no longer open. Not covered: the same refusals from a broker
that has no key (this stack's always has one), and a tool server's own
`unknown_tool` through the broker (502 `tool_backend_failed`): the tool server
here serves every tool the broker can name. Nor tool-server's own wait for a
slot for a large request: the `429 tool_busy` for a file in `accept` comes from
file-parser's queue, and tool-server's unit tests cover the other.

`crowd` sends no files. It first holds the 20 shared places with calls to a
mockexa that does not answer, and checks that each call past them is refused at
once (within a second) with `429 tool_busy` in the error format, with
`ZG-Failure-Source: upstream`.
Then it sends waves of N searches and pages at once for 20 seconds and counts the
answers: only 200 and that 429 pass, and each tool needs some 200s, at least
one a wave in all; a 503 or an error in another format fails.

`client routershim` stands in for the router in front of the gateways, in the
round with the gateway. It answers route previews for tools with this broker,
forwards tool calls to it and checks the replies as the router does, sends the
sealed model's calls to the model broker, and passes everything else to
mockupstream. What it simulates is listed in `client/routershim.go`: the trace
and bill on tool runs and, while `client loop` or `client loopload` runs, on
the model broker's answers (a different price each round, where the router
puts it on a sealed answer, booked in a ledger that `GET /shim/stats`
reports; off otherwise, so that the compare passes see the broker's answers
as they are), the error texts. It refuses to run with the
real Exa, whose calls it would not count. Its refusals before the broker, its mapping of
the broker's errors and its check of a 200 (with frames sealed in the test)
have unit tests: `go test ./...` in `client/`, after `./build.sh` has put the
protocol in `.build/`. What it leaves out of the router (repeated keys, the
signature, provider health, the account's own refusals) is listed in the same file.

## On the dev machine, real TDX

Create `ssh_config` and `known_hosts` first, from `ssh_config.example`.

```sh
./deploy.sh images && ./deploy.sh files      # from the Mac
ssh -F ssh_config tee-dev
cd /dstack/persistent/tee-tool
./ctl.sh up mock && ./ctl.sh client quote    # then the rest as above
./ctl.sh down
```

`ctl.sh` refuses to start there without `/var/run/dstack.sock`; it never falls
back to the mock TEE. Container logs on such a machine may be public.

`client quote` proves that a genuine, non-debug TDX VM issued a quote naming the
encryption key and signer in use, and that they match the chain. It does not
prove that the broker asked for that quote: root on the machine can ask
`dstack.sock` for one over anything, and the compose file is not checked against
the measurement. It saves the quote to `reports/quote.json`, which
`.build/client-mac verify FILE` checks again elsewhere.

## The round with the gateway (dev machine, mockexa only)

```sh
GATEWAY_LOOP_CAP=64 GATEWAY_LOOP_PER_CALLER=16 \
./ctl.sh up mock gateway   # the stack, plus the model broker, routershim, five gateways
                           # (up mock gateway all: a sixth with more tools on, GATEWAY_ALL_TOOLS)
./ctl.sh compare           # gwcompare: main and the new build, each setting
./ctl.sh client loop       # the tool loop, end to end
./ctl.sh gwload            # cap, cap+2, cap+42, cap+92 loops in flight, and memory
GWLOAD_SIZE=10480000 ./ctl.sh gwload 8 16 32 64   # each request just under the gateway's 10 MiB;
                           # stops past GWLOAD_STOP_MIB (1536) of gateway memory, or when a
                           # service on the way is killed at its mem_limit
./ctl.sh scan              # also the gateways' logs and /metrics, the model broker
./ctl.sh down
```

`GATEWAY_LOOP_CAP` and `GATEWAY_LOOP_PER_CALLER` are the tool-loop caps the
gateways run with (`ZG_GATEWAY_TOOL_LOOP_MAX_INFLIGHT`,
`ZG_GATEWAY_TOOL_LOOP_MAX_PER_CALLER`); there is no default, since the build
under test decides them, and `gwload` checks against the same numbers. A build
without a per-caller cap (275b4f5) needs `GATEWAY_LOOP_PER_CALLER=0`, and
`GATEWAY_BASE=d3434e2` for its main. With `GWLOAD_SIZE`, the counts of loops
started at once are not checked (an early loop can end while a large upload is
still being read): run the levels without it for those. In this round both brokers take 200 at once, not 20: the model broker's config
says so, and `ctl.sh up … gateway` gives the tool broker a copy of
`broker/config.yaml` with 200 (its comments still say 20), so that the
gateway's tool-loop cap, not a broker, refuses the excess. `gwload` reads both
caps from the brokers' own start-up logs and refuses to run unless the
tool-loop cap is below them; `crowd` and `load`, which test the tool broker's
20, refuse to run in this round. With up to 64 large requests at once, the
model broker (1 GiB) may be the first to reach its memory limit. The services that carry
the large requests have a `mem_limit` and no swap (gateway-search 2560 MiB,
broker-model 1 GiB, mockupstream 768 MiB, routershim 512 MiB), so that the 8 GiB
machine stays up; `gwload` refuses to run unless `docker stats` shows those
limits, prints the sampled peak (about one sample a second) of each and of the
tool broker, and stops at the first level that kills one. The downstream
limits may end a 10 MiB run before 64: the report then names the level reached
and the service that stopped.
Not covered: a key past its own cap while other keys fill the gateway (the
per-caller 429 before the gateway's 503), and the key's other spellings
(`x-api-key`, `Bearer` in other cases).

The gateways verify real quotes, so this round runs only under TDX. They all
have the same flags but for the tools in `-seal-models`: `gateway-main`
(main); `gateway-off` (the new build, tools off); `gateway-search` (Web Search
only, `GATEWAY_SEARCH_TOOLS`, the first release's setting); with `all`,
`gateway-new` (`GATEWAY_ALL_TOOLS`: `tool:web_search` first, then any of
`tool:web_fetch`, `tool:file_parse`, `tool:datetime`; no default, `up ... all`
refuses to start without it). A build refuses at startup a tool it does not
have: for one with Web Fetch and datetime but no File Parse, set
`GATEWAY_ALL_TOOLS=tool:web_search,tool:web_fetch,tool:datetime`. `client loop`
runs a case that needs a tool only when gateway-new has it on, and reports the
others as `SKIP`: not covered, neither passed nor failed. Without `all` it sends
its other cases to `gateway-search`. `gateway-main-star` and `gateway-star` seal every model (`*`), which
turns no tool on: a variant of tools off. Only gwcompare's fixed requests
reach gateway-off and the two `*` gateways, none with the scan's markers: for
them the scan shows that their logs and metrics were read. gateway-main also
gets `client loop`'s search beside a PDF, which carries markers. They run with
`-onchain=false`, so the chain's check of the signer is not tested.

routershim gives each tool call the router's time (router 60ba2fba3): 55 s
from its arrival; with less than 25 s left (40 s for file-parse) it answers 408
`request_timeout` without sending, and it cuts an attempt at the end (502
`provider_error` before the broker's headers, 502 `invalid_sealed_response`
while its 200 is read). `client loop` shrinks that budget for two cases with `POST
/shim/tool-budget` (`{"total","floor","file_floor"}` in ms) and puts it back
with `DELETE`; it also puts it back when it starts, and a shrunk budget lapses
after 2 minutes. It prices a unit of
web-fetch at 5000 and of the other tools at 20000, so a fee under the wrong
name shows.

The sealed model is `mock-model`: a chatbot broker (`broker-model`, with its own
MySQL) in front of mockupstream, so the gateways get a real quote and signature.
Its provider key is hardhat's account 3, the same account the accept suite uses
as a caller outside the tool broker's whitelist; that is two roles on two
brokers and does not change either.

`compare` runs gwcompare three or four times, each pass main and one setting
of the build under test, named `new` (gwcompare lists the differences it
expects of that name only), 11 s apart so that no pass meets the other
gateways' 10 s catalog cache. First the tools off; with `all`, gateway-new's
tools (gwcompare's `-tools` without `file_parse`, which has no case there);
then the Web Search only setting: its loop cases only checked for sanity, every
other case, the file ones included, compared with main as it is (with
`file_parse` off a file must change nothing). Last, main and the new build both with `*`: no unexplained difference (the
`/v1/tools` 404s are gwcompare's listed ones; its first request, which checks
that main answers at all, asks for mock-model), on mock-model's chat and
messages cases, the `/v1/tools` cases and `/v1/models` only; a run with no
chat or messages case counts as broken. This stack can seal no other model,
and under `*` `0g/auto` is sealed as a model rather than routed, so main fails
`plain-model` and `0g/auto` under `*` for want of a quote: they are left to the
gateway repository's own comparison. `client loop` checks its `501 tools_not_enabled` and a search beside
a file. ARGS go to the first pass only. All passes skip the
cases that script the upstream's errors
(`X-0G-Mock-*`, `-no-scripted`), which broker-model does not pass through, and
sealed images, speech and embeddings (`-no-sealed-media`); the gateway
repository's own comparison runs those against mockupstream directly.

`client loop` scripts the model with `MOCKTOOL` lines and checks searches,
pages (the user's links and search results allowed, links in system, assistant
and tool messages refused), `max_uses`, name clashes, PDFs (one parse each, one
at a time, the cache, a damaged file, the broker's file places full), in chat
and messages, streamed and not; the pages and PDFs only with `all` (otherwise
`SKIP`). It reads routershim's counts (`GET /shim/stats`) to check that no
model was called and that parses did not overlap; the search cases are the
control that it counts model calls and tool runs at all. Every good answer
must carry no `x_0g_tools` and one `x_0g_trace` (contract 5.7; gateway #309 on):
at the top level, in a chat stream's last chunk before `[DONE]` with no
`choices`, in a messages stream's `message_delta`; naming the last model
round's request id and a provider; and whose `billing` is the sum of what
routershim billed meanwhile, the searches' fee in `input_cost` and
`total_cost` and in `web_search_cost`. A gateway that still lists
`x_0g_tools` fails every loop case. `gwload` checks of each 200 only the
trace's place and its search fee. For a search answer
whose `_e2ee` repeats one of the three members above, routershim changes the
broker's 200 (`POST /shim/tamper`): past its own check, the gateway must end
the request with 502 `invalid_sealed_response` and `X-Should-Retry: false`;
before it, routershim withholds the answer as the router does and the model
must be told the call failed; the results reach the model in neither. `gwload` spreads the
loops over made-up API keys, no more per key than the per-caller cap, and
checks that every loop succeeds up to the gateway's tool-loop cap, that past it
exactly the cap succeed when started at once and the excess gets
`503 tool_loop_busy` with Retry-After, and nothing else. With a per-caller cap
below the gateway's, it first starts the per-caller cap plus 4 (at most the
gateway's cap) from one key at once: exactly the per-caller cap succeed, the
rest get `429 tool_loop_caller_limit` with Retry-After.

Not covered here: the billing a loop's `x_0g_trace` leaves out (a cost not
known, two currencies), the trace of a failed loop, the trace beside the usage
when a chat stream asks for `include_usage`, `sent_query`/`redactions`,
`X-Should-Retry` after billed calls, the round cap and the last round without
tools, dropping the caller's calls beside a server tool's, the query length
limit, files over 7 MiB, text files and other types, `file_id`, the file count
limit, `: ping` comments, the 501 when the tools are on but responses are not
verified, `web_search` and `web_fetch` listed together where only Web Search is
on, a search beside a file in `/v1/messages` or with `preferred` transit, the `openrouter:` spellings
other than `openrouter:web_fetch` where only Web Search is on, `n` other than 1
(400 `invalid_n`), the loop's time limits (504 `tool_loop_timeout`), 502
`invalid_sealed_response` for a tool 200 that fails other checks than a
repeated `_e2ee` member, 503 `pinned_provider_unavailable`,
`0g/auto` with files, `preferred` transit, URL normalization, and links found
in fetched pages. Where routershim falls short of the router (large bodies at
once, the signature check, provider health) is listed in
`client/routershim.go`: those differences show up only against the real
router, on staging.

## Real Exa

Only on the dev machine, only with a test key, never with real queries.

```sh
EXA_KEY_FILE=/path/to/file ./deploy.sh key       # from the Mac, through stdin to .env
# on the machine
./ctl.sh up real
./ctl.sh client search && ./ctl.sh client fetch && ./ctl.sh scan
./ctl.sh down
./deploy.sh unkey                            # from the Mac: deletes .env
```

Do not run `docker compose config` or `docker inspect` while the key is there:
both print it. The client keeps a running total in `reports/exa-requests` and
refuses to pass 100 requests; it counts 3 for each search or page, because
tool-server may retry twice. Everything else that calls a tool refuses to run
against the real Exa.
