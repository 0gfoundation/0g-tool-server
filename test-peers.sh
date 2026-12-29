#!/bin/bash
# Checks tool-shell against the real code of its callers: the gateway's checks of
# the quote and the signature, and the router's VerifyToolResponse. The
# repositories are only read: their source comes out of git at fixed commits.
# dstack and Exa are false, so DCAP, which needs TDX, is not checked.
#
#   GATEWAY_REPO=<clone of 0g-pc> ROUTER_REPO=<clone of 0g-router> ./test-peers.sh
set -euo pipefail
cd "$(dirname "$0")"
: "${GATEWAY_REPO:?clone of 0g-pc}" "${ROUTER_REPO:?clone of 0g-router}"
# ROUTER is the head of 0g-router #2457; take main once VerifyToolResponse is there.
GATEWAY=${GATEWAY:-c06e382} ROUTER=${ROUTER:-4a1a6d14a}
work=$(mktemp -d)
server=
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$work"' EXIT
peers=$PWD/internal/shell/testdata/peers
mkdir "$work/gateway" "$work/router"
git -C "$GATEWAY_REPO" archive "$GATEWAY" client protocol | tar -x -C "$work/gateway"
git -C "$ROUTER_REPO" archive "$ROUTER" backend | tar -x -C "$work/router"
cp "$peers/gateway_route_test.go" "$work/gateway/client/route/tool_shell_test.go"
cp "$peers/gateway_core_test.go" "$work/gateway/client/core/tool_shell_test.go"
cp "$peers/router_test.go" "$work/router/backend/pkg/contract/tool_shell_test.go"

# Built side by side; the router's test needs the exchange of the gateway's.
go test -c -o "$work/shell.test" ./internal/shell & a=$!
(cd "$work/gateway/client" && go test -c -o "$work/" ./route ./core) & b=$!
(cd "$work/router/backend" && go test -c -o "$work/" ./pkg/contract) & c=$!
wait $a; wait $b; wait $c

export PEERS_ADDR=127.0.0.1:${PEERS_PORT:-13080} PEERS_TOKEN=test-token-with-at-least-32-bytes PEERS_EXCHANGE=$work/exchange.json
"$work/shell.test" -test.run '^TestServePeers$' & server=$!
curl --noproxy '*' -sf -o /dev/null --retry 50 --retry-delay 1 --retry-connrefused "http://$PEERS_ADDR/v1/quote"
# The output is checked: a test that is renamed or skipped also exits with 0.
run() { "$work/$1.test" -test.v -test.run "^$2\$" | tee "$work/log"; grep -q "^--- PASS: $2 " "$work/log"; }
run route TestToolShell
run core TestToolShellOldKey
run contract TestToolShell
