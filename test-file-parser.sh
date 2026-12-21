#!/bin/sh
# Runs the tests that need poppler inside the file-parser image, with the same
# restrictions as in production.
set -eu
cd "$(dirname "$0")"
bin=$(mktemp -d)
image=file-parser-test
trap 'rm -rf "$bin"; docker rmi "$image" >/dev/null 2>&1 || true' EXIT
chmod 755 "$bin"

docker build -q --platform linux/amd64 --target file-parser -t "$image" .
for pkg in internal/pdftext cmd/file-parser; do
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$bin/test" "./$pkg"
	docker run --rm --platform linux/amd64 --network none --read-only \
		--tmpfs /tmp:size=64m,mode=1777,noexec,nosuid,nodev \
		--cap-drop ALL --security-opt no-new-privileges \
		--cpu-period 100000 --cpu-quota 200000 --memory 2304m --memory-swap 2304m --pids-limit 64 \
		-e REQUIRE_POPPLER=1 -v "$bin:/test:ro" --entrypoint /test/test "$image"
done
