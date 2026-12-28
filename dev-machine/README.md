# Integration test on a TDX machine

Runs tool-server and file-parser behind the real broker, in one Docker Compose
stack: a local hardhat chain, MySQL, the broker with all three tools, the two
servers and optionally `mockexa`. A test
client talks to the broker directly. There is no router, gateway or billing.

The same scripts run on a Mac, with the broker's mock TEE, and on a TDX dev
machine (dstack), with the real one. Everything here is a test credential: the
wallet keys are hardhat's published ones, and nothing touches a real chain.

## Build

The broker, the 0G PC protocol and the contract come out of their repositories
at the commits pinned in `build.sh`; tool-server is the commit checked out here.
Uncommitted changes to it are not built; the client and the Dockerfiles here are
used as they are, and the client compiles `internal/pdfgen` from this checkout. It needs Go 1.27 (or an older Go allowed to
download it) and a Docker whose `docker save` has `--platform`; the stack needs
Compose 2.24 and, on its first start, the internet for the Solidity compiler.

Until they are merged, the pinned commits are only on the branches of
0g-serving-broker #819 and the 0g-pc-e2ee tool `tool` field branch. Pin the
merged commits afterwards.

CI does not build `client/`, whose dependencies are private: build it here after
changing it.

```sh
export BROKER_REPO=...    # clone of 0g-serving-broker
export PROTOCOL_REPO=...  # clone of 0g-pc-e2ee
export CONTRACT_REPO=...  # clone of 0g-serving-contract
./build.sh                # TOOL=<commit> builds another tool-server
```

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
./ctl.sh scan 13800138000 555-2671 '4111 1111' 192.168.77.13
./ctl.sh down
```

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
repeated: for the count) and that a body that is not an object is still
`encryption_required` past the count. Not covered: the same refusals from a broker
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
