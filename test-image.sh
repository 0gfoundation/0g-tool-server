#!/bin/sh
# Checks in the production image of tool-server that its environment cannot
# change where queries go. As root, to replace files of the container; without a
# network, so that nothing can leave.
set -eu
cd "$(dirname "$0")"
bin=$(mktemp -d)
image=tool-server-test
trap 'rm -rf "$bin"; docker rmi "$image" >/dev/null 2>&1 || true' EXIT
chmod 755 "$bin"

docker build -q --platform linux/amd64 --target tool-server -t "$image" .
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$bin/test" ./cmd/tool-server
# The output is checked: a test that is renamed or skipped also exits with 0.
docker run --rm --platform linux/amd64 --network none --add-host api.exa.ai:127.0.0.1 --user 0:0 \
	-e IMAGE_TEST=1 -v "$bin:/test:ro" --entrypoint /test/test "$image" -test.v -test.run '^TestImage$' >"$bin/log" 2>&1 || { cat "$bin/log"; exit 1; }
cat "$bin/log"
grep -q '^--- PASS: TestImage ' "$bin/log"
