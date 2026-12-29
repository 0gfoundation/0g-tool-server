#!/bin/bash
# Builds the test images for linux/amd64. The repositories are only read: the
# source comes out of git at fixed commits, tool-server's at TOOL (HEAD). With
# GATEWAY_REPO (a clone of 0g-pc-e2ee that has both commits), also the two
# gateway images for the round with the gateway: GATEWAY, the build under test,
# and GATEWAY_BASE, the commit of main it is compared with (where GATEWAY's
# branch left main). Without it the gateway images are not rebuilt: an older
# pair would still be sent by deploy.sh, and ./ctl.sh up prints their commits.
set -euo pipefail
cd "$(dirname "$0")"
: "${BROKER_REPO:?clone of 0g-serving-broker}" "${PROTOCOL_REPO:?clone of 0g-pc-e2ee}" "${CONTRACT_REPO:?clone of 0g-serving-contract}"
BROKER=${BROKER:-9b58f3a7} PROTOCOL=53065b1 TOOL=$(git -C .. rev-parse --short "${TOOL:-HEAD}")
GATEWAY=${GATEWAY:-} GATEWAY_BASE=${GATEWAY_BASE:-53065b1}
# No default: the gateway under test turns the tools on by name (tool:web_search).
[ -z "${GATEWAY_REPO:-}" ] || [ -n "$GATEWAY" ] || { echo "GATEWAY: the gateway commit under test" >&2; exit 1; }
echo "tool-server at $TOOL"
# The chain runs the contract commit broker $BROKER pins as its submodule
# api/libs/0g-serving-contract (9ee93c22: 3ceeff03; on main since 9c630464: 4fdacff).
# all-in-one's raven20241/hardhat-compute-network-contract:dev dates from 2025-05 and
# lacks getAccountsByProvider, which this broker calls at startup.
CONTRACT=$(git -C "$BROKER_REPO" rev-parse "$BROKER:api/libs/0g-serving-contract") || { echo "broker $BROKER has no contract submodule pin" >&2; exit 1; }
git -C "$CONTRACT_REPO" cat-file -e "$CONTRACT^{commit}" 2>/dev/null || { echo "CONTRACT_REPO lacks $CONTRACT, which broker $BROKER pins: fetch it" >&2; exit 1; }
echo "contract at $CONTRACT, as broker $BROKER pins it"
rm -rf .build && mkdir -p .build/broker .build/pc .build/contract .build/tool .build/img-broker .build/img-client
git -C "$CONTRACT_REPO" archive $CONTRACT | tar -x -C .build/contract
git -C "$BROKER_REPO" archive $BROKER api | tar -x -C .build/broker
# The broker's example nginx for a tool service, at the same commit (compose.yml
# nginx-tool, for ctl.sh edge-nginx only). Brokers before 72f1d720 have none.
if [ -f .build/broker/api/inference/integration/provider/nginx.tool.conf ]; then
  cp .build/broker/api/inference/integration/provider/nginx.tool.conf broker/nginx.tool.conf
else
  rm -f broker/nginx.tool.conf; echo "broker $BROKER has no nginx.tool.conf: edge-nginx will not run"
fi
git -C "$PROTOCOL_REPO" archive $PROTOCOL protocol client | tar -x -C .build/pc
git -C .. archive $TOOL | tar -x -C .build/tool

export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
(cd .build/broker/api && go build -trimpath -buildvcs=false -o ../../img-broker/broker .) &
(cd client && go build -trimpath -buildvcs=false -o ../.build/img-client/client .) &
wait %1 || { kill %2 2>/dev/null; wait %2 || true; exit 1; }; wait %2
# The same client for an Apple silicon Mac, to verify a saved quote elsewhere.
(cd client && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o ../.build/client-mac .)

cp broker/Dockerfile .build/img-broker/; cp client/Dockerfile .build/img-client/
docker build -q --platform linux/amd64 -t broker:dev --label "source=broker@$BROKER" .build/img-broker
docker build -q --platform linux/amd64 -t tee-tool-client:dev --label "source=dev-machine@$(git -C .. describe --always --dirty --exclude '*'),protocol@$PROTOCOL" .build/img-client
docker build -q --platform linux/amd64 -t tool-server:dev --label "source=tool-server@$TOOL" --target tool-server .build/tool
docker build -q --platform linux/amd64 -t tool-server-mockexa:dev --label "source=tool-server@$TOOL" --target tool-server-mockexa .build/tool
docker build -q --platform linux/amd64 -t mockexa:dev --label "source=tool-server@$TOOL" --target mockexa .build/tool
docker build -q --platform linux/amd64 -t file-parser:dev --label "source=tool-server@$TOOL" --target file-parser .build/tool
docker build -q --platform linux/amd64 -f hardhat/Dockerfile -t hardhat-contract:dev --label "source=contract@$CONTRACT" .build/contract
# By platform: a Mac would otherwise only have the arm64 one, which the machine cannot run.
docker pull -q --platform linux/amd64 mysql:8.0
docker pull -q --platform linux/amd64 nginx:1.27-alpine

[ -n "${GATEWAY_REPO:-}" ] || exit 0
echo "gateway at $GATEWAY, main at $GATEWAY_BASE"
rm -rf .build/gw .build/gw-base .build/img-gw .build/img-gw-base
mkdir -p .build/gw .build/gw-base .build/img-gw/bin .build/img-gw-base/bin
git -C "$GATEWAY_REPO" archive $GATEWAY client protocol | tar -x -C .build/gw
git -C "$GATEWAY_REPO" archive $GATEWAY_BASE client protocol | tar -x -C .build/gw-base
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
(cd .build/gw/client && go build -trimpath -buildvcs=false -o ../../img-gw/bin/ ./cmd/gateway ./cmd/mockupstream ./cmd/gwcompare) &
(cd .build/gw-base/client && go build -trimpath -buildvcs=false -o ../../img-gw-base/bin/ ./cmd/gateway) &
wait %1 || { kill %2 2>/dev/null; wait %2 || true; exit 1; }; wait %2
cp gateway/Dockerfile .build/img-gw/; cp gateway/Dockerfile .build/img-gw-base/
docker build -q --platform linux/amd64 -t gateway:dev --label "source=gateway@$GATEWAY" .build/img-gw
docker build -q --platform linux/amd64 -t gateway-main:dev --label "source=gateway@$GATEWAY_BASE" .build/img-gw-base
