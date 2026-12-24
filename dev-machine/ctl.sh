#!/bin/sh
# Runs the stack. Same script on the Mac and on the dev machine (BusyBox sh).
#   ./ctl.sh up mock|real   start, with mock Exa or the real one (not on a Mac);
#                           BROKER_GOMEMLIMIT=700MiB gives the broker a Go memory limit
#   ./ctl.sh client ARGS    run the test client in the stack's network
#   ./ctl.sh scan [WORD...] search all logs and MySQL for what the client sent
#   ./ctl.sh isolation      check that file-parser has no network, and restarts
#   ./ctl.sh load [N...]    N large files in flight: other tools and memory
#   ./ctl.sh wide           8 MB sealed requests refused undecoded: time, memory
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

# How many calls tool-server has logged.
tool_runs() { dc logs --no-color --no-log-prefix tool-server 2>/dev/null | grep -c '"msg":"tool run"' || true; }
# forwarded COUNT: since COUNT, tool-server must have got the calls the client
# meant it to get, and none of those the broker had to refuse.
forwarded() {
  want=$(tail -n 1 reports/tool-runs); sleep 1
  for _ in 1 2 3 4 5 6 7 8 9 10; do # cancelled calls are logged a little later
    got=$(($(tool_runs) - $1)); [ $got -lt "$want" ] || break; sleep 1
  done
  # A call wrongly forwarded can make up for one not logged yet: settle, count again.
  sleep 3; got=$(($(tool_runs) - $1))
  if [ $got = "$want" ]; then echo "PASS  tool-server got $got calls: none that the broker refused"
  else echo "FAIL  tool-server got $got calls, want $want"; return 1; fi
}
# file-parser must not keep a file. A restart would clear /tmp, so check before.
nothing_left() {
  for _ in 1 2 3 4 5; do # a cancelled file is removed a little later
    left=$(dc exec -T file-parser find /tmp ! -path /tmp) || { echo "FAIL  cannot list file-parser's /tmp"; return 1; }
    [ -n "$left" ] || { echo "PASS  file-parser's /tmp is empty"; return 0; }
    sleep 1
  done
  echo "FAIL  files were left in file-parser's /tmp"; return 1
}

# The account outside the whitelist (accept) must have left no row: the broker
# keeps whitelisted calls only in hourly_usage_stat, so the per-user tables stay
# empty. The whitelisted calls' rows there show the queries can see a row.
no_rows() {
  q() { dc exec -T -e MYSQL_PWD=123456 mysql mysql -uroot -N -e "$1"; }
  rows=$(q "SELECT (SELECT COUNT(*) FROM provider.request) + (SELECT COUNT(*) FROM provider.user)
    + (SELECT COUNT(*) FROM provider.user_daily_stat) + (SELECT COUNT(*) FROM provider.pending_settlement)
    + (SELECT COUNT(*) FROM provider.hourly_usage_stat WHERE is_whitelisted = 0)") || { echo "FAIL  cannot query MySQL"; return 1; }
  listed=$(q "SELECT COUNT(*) FROM provider.hourly_usage_stat WHERE is_whitelisted = 1") || { echo "FAIL  cannot query MySQL"; return 1; }
  # account 3, the client's otherKey, in any table, in any case
  # Dumped to a file first: a failed dump must not read as no match.
  other=$(dc exec -T -e MYSQL_PWD=123456 mysql sh -c 'mysqldump -uroot --all-databases --skip-extended-insert > /tmp/no-rows.sql &&
    { grep -a -i -c 90F79bf6EB2c4f870365E785982E1f101E93b906 /tmp/no-rows.sql; s=$?; rm -f /tmp/no-rows.sql; [ $s -le 1 ]; }') ||
    { echo "FAIL  cannot dump MySQL"; return 1; }
  if [ "$rows" = 0 ] && [ "$other" = 0 ] && [ "$listed" -gt 0 ]; then
    echo "PASS  no row for the account outside the whitelist ($listed whitelisted usage rows)"
  else echo "FAIL  rows: $rows per-user or not whitelisted, $other with account 3, $listed whitelisted"; return 1; fi
}

cmd=${1:-}; [ $# -gt 0 ] && shift
# Which Exa is running. Unknown is not mock: the budget depends on it.
exa=$(cat .exa 2>/dev/null || true)
case $exa:$cmd in
mock:*|real:*) ;;
*:client|*:scan|*:isolation|*:load|*:wide) echo "nothing is up: ./ctl.sh up mock|real" >&2; exit 1 ;;
*) exa=mock ;;
esac
export EXA=$exa
# Not with the real Exa: the client refuses load and wide itself, but only once
# the script has restarted the broker or sampled it; isolation restarts the
# services and runs docker inspect on tool-server, which then holds the key.
case $exa:$cmd in real:isolation|real:load|real:wide)
  echo "$cmd needs mockexa: down, then ./ctl.sh up mock" >&2; exit 1 ;;
esac
# The broker's Go memory limit, given to up and kept for the commands after
# it: a compose command run without it could recreate the broker without it.
[ "$cmd" = up ] || BROKER_GOMEMLIMIT=$(cat .gomemlimit 2>/dev/null || echo off)
export BROKER_GOMEMLIMIT=${BROKER_GOMEMLIMIT:-off}
case $TEE:$cmd in tdx:up|tdx:client|tdx:isolation|tdx:load|tdx:wide)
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
  for i in broker tool-server file-parser mockexa tee-tool-client hardhat-contract; do
    docker image inspect --format "$i: {{index .Config.Labels \"source\"}}" $i:dev
  done
  echo "broker GOMEMLIMIT: $BROKER_GOMEMLIMIT"; echo "$BROKER_GOMEMLIMIT" > .gomemlimit
  dc up -d --wait --wait-timeout 600 --remove-orphans
  # Only now: had it failed, a tool-server with the real key could still run,
  # and .exa is what makes the client keep to the budget.
  echo "$exa" > .exa
  ;;
client)
  ran=$(tool_runs); echo 0 > reports/tool-runs; chmod 666 reports/tool-runs
  dc run --rm -T client "$@"
  case ${1:-} in accept|degraded|parse|slow) forwarded "$ran" ;; esac
  [ "${1:-}" != accept ] || no_rows
  ;;
scan) . ./scan.sh ;;
isolation) . ./isolation.sh ;;
load) . ./load.sh ;;
wide) . ./wide.sh ;;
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
  rm -f .exa .gomemlimit .scan.* .load* .wide* reports/markers reports/urls reports/tool-runs
  ;;
*) sed -n '2,11p' "$0"; exit 2 ;;
esac
