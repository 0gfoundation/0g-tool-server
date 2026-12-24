#!/bin/bash
# Builds the six test images for linux/amd64. The repositories are only read:
# the source comes out of git at fixed commits, tool-server's at TOOL (HEAD).
set -euo pipefail
cd "$(dirname "$0")"
: "${BROKER_REPO:?clone of 0g-serving-broker}" "${PROTOCOL_REPO:?clone of 0g-pc-e2ee}" "${CONTRACT_REPO:?clone of 0g-serving-contract}"
BROKER=${BROKER:-2330270d} PROTOCOL=db1f28c TOOL=$(git -C .. rev-parse --short "${TOOL:-HEAD}")
echo "tool-server at $TOOL"
# The contract commit broker $BROKER pins as its submodule api/libs/0g-serving-contract.
# all-in-one's raven20241/hardhat-compute-network-contract:dev dates from 2025-05 and
# lacks getAccountsByProvider, which this broker calls at startup.
CONTRACT=3ceeff03ca66b07921a3579413accffe1d3a1446
rm -rf .build && mkdir -p .build/broker .build/pc .build/contract .build/tool .build/img-broker .build/img-client
[ "$(git -C "$BROKER_REPO" rev-parse $BROKER:api/libs/0g-serving-contract)" = $CONTRACT ] || { echo "broker $BROKER does not pin contract $CONTRACT" >&2; exit 1; }
git -C "$CONTRACT_REPO" archive $CONTRACT | tar -x -C .build/contract
git -C "$BROKER_REPO" archive $BROKER api | tar -x -C .build/broker
git -C "$PROTOCOL_REPO" archive $PROTOCOL protocol client | tar -x -C .build/pc
git -C .. archive $TOOL | tar -x -C .build/tool

export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
(cd .build/broker/api && go build -trimpath -buildvcs=false -o ../../img-broker/broker .) &
(cd client && go build -trimpath -buildvcs=false -o ../.build/img-client/client .) &
wait %1; wait %2
# The same client for an Apple silicon Mac, to verify a saved quote elsewhere.
(cd client && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o ../.build/client-mac .)

cp broker/Dockerfile .build/img-broker/; cp client/Dockerfile .build/img-client/
docker build -q --platform linux/amd64 -t broker:dev --label "source=broker@$BROKER" .build/img-broker
docker build -q --platform linux/amd64 -t tee-tool-client:dev --label "source=dev-machine@$(git -C .. describe --always --dirty --exclude '*'),protocol@$PROTOCOL" .build/img-client
docker build -q --platform linux/amd64 -t tool-server:dev --label "source=tool-server@$TOOL" --target tool-server .build/tool
docker build -q --platform linux/amd64 -t mockexa:dev --label "source=tool-server@$TOOL" --target mockexa .build/tool
docker build -q --platform linux/amd64 -t file-parser:dev --label "source=tool-server@$TOOL" --target file-parser .build/tool
docker build -q --platform linux/amd64 -f hardhat/Dockerfile -t hardhat-contract:dev --label "source=contract@$CONTRACT" .build/contract
# By platform: a Mac would otherwise only have the arm64 one, which the machine cannot run.
docker pull -q --platform linux/amd64 mysql:8.0
