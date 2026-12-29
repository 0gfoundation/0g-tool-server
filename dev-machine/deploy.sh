#!/bin/bash
# Sends the stack to the host tee-dev of ./ssh_config and nothing else.
#   ./deploy.sh images   all seven images, and the gateways' if built: docker save | gzip | ssh | docker load
#   ./deploy.sh files    the compose files and scripts
#   ./deploy.sh key      the Exa test key in $EXA_KEY_FILE, through standard input, to .env (600)
#   ./deploy.sh unkey    delete .env on the machine
# Then on the machine: /dstack/persistent/tee-tool/ctl.sh ...
set -euo pipefail
cd "$(dirname "$0")"
DIR=/dstack/persistent/tee-tool
remote() { ssh -F ssh_config -o BatchMode=yes tee-dev "$@"; }

case ${1:-} in
images)
  # mysql is public, but sent too so that both machines run the same image.
  imgs="broker:dev tool-server:dev mockexa:dev file-parser:dev tee-tool-client:dev hardhat-contract:dev mysql:8.0"
  ! docker image inspect gateway:dev gateway-main:dev >/dev/null 2>&1 || imgs="$imgs gateway:dev gateway-main:dev"
  # In parallel: each is one ssh stream, and the link is the slow part. When
  # one fails the others are stopped, not left sending in the background.
  pids=
  trap '[ -z "$pids" ] || kill $pids 2>/dev/null || true' EXIT
  for img in $imgs; do
    echo "$img: $(docker image inspect --format '{{.Id}}' "$img")"
    docker save --platform linux/amd64 "$img" | gzip -1 | remote 'gunzip | docker load -q' &
    pids="$pids $!"
  done
  for p in $pids; do wait "$p"; done # set -e: the first that failed stops it
  pids=
  ;;
files)
  remote "mkdir -p $DIR/broker $DIR/reports && rm -f $DIR/compose.mock-tee.yml"
  COPYFILE_DISABLE=1 tar --no-xattrs -c compose.yml compose.tdx.yml compose.mock-exa.yml compose.real-exa.yml compose.gateway.yml ctl.sh scan.sh isolation.sh load.sh wide.sh gwload.sh broker/config.yaml broker/config.model.yaml | remote "tar -x -o -C $DIR"
  ;;
key)
  # The key never becomes an argument or output: the file goes to sed's input,
  # and the result to ssh's input. umask makes the file 600 from the start.
  # Accepts a bare key or a line EXA_API_KEY=...; whitespace is dropped.
  : "${EXA_KEY_FILE:?absolute path of the file holding the Exa test key}"
  sed -n '1{s/^[[:space:]]*//;s/^EXA_API_KEY=//;s/^/EXA_API_KEY=/;p;}' "$EXA_KEY_FILE" | tr -d ' \t\r' |
    remote "umask 077 && cat > $DIR/.env && chmod 600 $DIR/.env && stat -c '%a %s' $DIR/.env"
  ;;
unkey)
  remote "rm -f $DIR/.env && ls -la $DIR"
  ;;
*) sed -n '2,7p' "$0"; exit 2 ;;
esac
