#!/bin/sh
# Runs the stack. Same script on the Mac and on the dev machine (BusyBox sh).
#   ./ctl.sh up mock|real   start, with mock Exa or the real one (not on a Mac)
#   ./ctl.sh client ARGS    run the test client in the stack's network
#   ./ctl.sh scan [WORD...] search all logs and MySQL for what the client sent
#   ./ctl.sh logs SERVICE   show a service's log
#   ./ctl.sh down           stop and remove the containers and the test database
set -eu
cd "$(dirname "$0")"
# The mock TEE only on the Mac: its keys are public. Anywhere else the real
# one, or nothing.
if [ "$(uname -s)" = Darwin ]; then
  export TEE=mock
  # A Mac can also drive another machine's Docker, where the mock must not run.
  case ${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')} in
  unix://*) ;;
  *) echo "Docker is not local: refusing to run the mock TEE elsewhere" >&2; exit 1 ;;
  esac
else
  export TEE=tdx
fi
[ $TEE = tdx ] && tee=compose.tdx.yml || tee=compose.mock-tee.yml
dc() { docker compose -f compose.yml -f $tee -f compose.$exa-exa.yml "$@"; }

cmd=${1:-}; [ $# -gt 0 ] && shift
# Which Exa is running. Unknown is not mock: the budget depends on it.
exa=$(cat .exa 2>/dev/null || true)
case $exa:$cmd in
mock:*|real:*) ;;
*:client|*:scan) echo "nothing is up: ./ctl.sh up mock|real" >&2; exit 1 ;;
*) exa=mock ;;
esac
export EXA=$exa
case $TEE:$cmd in tdx:up|tdx:client)
  [ -S /var/run/dstack.sock ] || { echo "no /var/run/dstack.sock: refusing to run without the real TEE" >&2; exit 1; }
esac
case $cmd in
up)
  case ${1:-} in mock|real) ;; *) echo "up mock|real" >&2; exit 2;; esac
  # Replacing a container drops its log, and with it what scan should have seen.
  [ ! -s reports/markers ] || { echo "the client has run: scan if you need to, then down" >&2; exit 1; }
  if [ "$1" = real ]; then
    [ $TEE = tdx ] || { echo "the real Exa only on the dev machine" >&2; exit 1; }
    [ -f .env ] || { echo ".env is missing" >&2; exit 1; }
    echo real > .exa
  fi
  exa=$1; export EXA=$exa
  mkdir -p reports; chmod 777 reports # the client runs as nobody
  for i in broker tool-server mockexa tee-tool-client hardhat-contract; do
    docker image inspect --format "$i: {{index .Config.Labels \"source\"}}" $i:dev
  done
  dc up -d --wait --wait-timeout 600 --remove-orphans
  # Only now: had it failed, a tool-server with the real key could still run,
  # and .exa is what makes the client keep to the budget.
  echo "$exa" > .exa
  ;;
client) dc run --rm -T client "$@" ;;
scan) . ./scan.sh ;;
logs) dc logs --no-color "$@" ;;
ps) dc ps -a ;;
down)
  # First by label and regardless of errors: Compose 2.26 gives up when a
  # container is already gone, and the one with the Exa key must not stay.
  ours() { docker ps -aq --filter label=com.docker.compose.project=tee-tool; }
  ids=$(ours)
  [ -z "$ids" ] || docker rm -f $ids || true
  # By project name, without the overlays: works with .env already deleted.
  docker compose -p tee-tool down -v --remove-orphans || true
  [ -z "$(ours)" ] || { echo "containers are still there: run down again" >&2; exit 1; }
  rm -f .exa .scan.* reports/markers reports/urls
  ;;
*) sed -n '2,7p' "$0"; exit 2 ;;
esac
