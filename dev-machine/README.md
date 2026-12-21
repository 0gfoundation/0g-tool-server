# Integration test on a TDX machine

Runs tool-server behind the real broker, in one Docker Compose stack: a local
hardhat chain, MySQL, the broker, tool-server and optionally `mockexa`. A test
client talks to the broker directly. There is no router, gateway or billing.

The same scripts run on a Mac, with the broker's mock TEE, and on a TDX dev
machine (dstack), with the real one. Everything here is a test credential: the
wallet keys are hardhat's published ones, and nothing touches a real chain.

## Build

The broker, the 0G PC protocol and the contract come out of their repositories
at the commits pinned in `build.sh`; tool-server is the commit checked out here.
Uncommitted changes to it are not built; the client and the Dockerfiles here are
used as they are. It needs Go 1.27 (or an older Go allowed to
download it) and a Docker whose `docker save` has `--platform`; the stack needs
Compose 2.24 and, on its first start, the internet for the Solidity compiler.

Until they are merged, the pinned commits are only on branches: the broker's on
`jake11/tool-broker` (0g-serving-broker #814), the protocol's on
`jake11/tool-protocol` (0g-pc-e2ee #291). Pin the merged commits afterwards.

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
./ctl.sh client bench -n 50        # latency
./ctl.sh scan 13800138000 555-2671 '4111 1111' 192.168.77.13
./ctl.sh down
```

`accept` puts a random marker in every query and records it. `scan` searches
every log and MySQL for the markers, the first result URL of each `client search`
and the words given, and fails on any hit. Run it before `down`: logs go with
their containers. For the same reason `up` refuses once the client has run.

## On the dev machine, real TDX

Create `ssh_config` and `known_hosts` first, from `ssh_config.example`.

```sh
./deploy.sh images && ./deploy.sh files      # from the Mac
ssh -F ssh_config tee-dev
cd /dstack/persistent/tee-tool
./ctl.sh up mock && ./ctl.sh client quote    # then accept, scan as above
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
./ctl.sh client search && ./ctl.sh scan
./ctl.sh down
./deploy.sh unkey                            # from the Mac: deletes .env
```

Do not run `docker compose config` or `docker inspect` while the key is there:
both print it. The client keeps a running total in `reports/exa-requests` and
refuses to pass 100 requests; it counts 3 for each search, because tool-server
may retry twice. `accept` and `bench` refuse to run against the real Exa.
