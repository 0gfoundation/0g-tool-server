#!/bin/sh
# Checks that the image of tool-shell runs tool-shell as its own user, with a
# false dstack and a false tool-server, and without a network.
set -eu
cd "$(dirname "$0")"
bin=$(mktemp -d)
image=tool-shell-test
trap 'rm -rf "$bin"; docker rmi "$image" >/dev/null 2>&1 || true' EXIT
chmod 755 "$bin"

docker build -q --platform linux/amd64 --target tool-shell -t "$image" .
# The test below names the program itself, so check what the image starts.
config=$(docker inspect -f '{{json .Config.Entrypoint}} {{json .Config.Cmd}} {{.Config.User}}' "$image")
[ "$config" = '["/tool-shell"] null 65532:65532' ] || { echo "the image starts $config"; exit 1; }
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$bin/test" ./cmd/shell
# The output is checked: a test that is renamed or skipped also exits with 0.
docker run --rm --platform linux/amd64 --network none --add-host tool-server:127.0.0.1 \
	--read-only --tmpfs /tmp:mode=1777 --tmpfs /var/run:mode=1777 --cap-drop ALL --security-opt no-new-privileges \
	-e IMAGE_TEST=1 -v "$bin:/test:ro" --entrypoint /test/test "$image" -test.v -test.run '^TestImage$' >"$bin/log" 2>&1 || { cat "$bin/log"; exit 1; }
cat "$bin/log"
grep -q '^--- PASS: TestImage ' "$bin/log"
