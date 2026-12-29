#!/bin/sh
# Runs the stack. Same script on the Mac and on the dev machine (BusyBox sh).
#   ./ctl.sh up mock|real [gateway [all]]   start, with mock Exa or the real one
#                           (not on a Mac); gateway adds five gateways (dev machine
#                           only), all a sixth with all three tools on (a build
#                           that has them), with GATEWAY_LOOP_CAP and
#                           GATEWAY_LOOP_PER_CALLER, the gateways' tool-loop caps
#                           (0: no per-caller cap); BROKER_GOMEMLIMIT=700MiB gives the
#                           broker a Go memory limit
#   ./ctl.sh compare ARGS   gwcompare: main and the new gateway's settings
#                           (tools off, Web Search, all three when up) and both
#                           with *; ARGS (such as -run) only for the first pass
#   ./ctl.sh gwload [N...]  N tool loops in flight (Web Search only), and memory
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
# The round with the gateways, while it is up.
# .round is "gateway", or "gateway all" with the all-tools gateway (a profile).
round() {
  case $(cat .round 2>/dev/null) in
  gateway) echo "-f compose.gateway.yml" ;;
  "gateway all") echo "-f compose.gateway.yml --profile all-tools" ;;
  esac
}
alltools() { [ "$(cat .round 2>/dev/null)" = "gateway all" ]; }
dc() { docker compose -f compose.yml -f $tee -f compose.$exa-exa.yml $(round) "$@"; }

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
*:client|*:scan|*:isolation|*:load|*:wide|*:compare|*:gwload) echo "nothing is up: ./ctl.sh up mock|real" >&2; exit 1 ;;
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
# The gateways' tool-loop caps, kept from up like the memory limit.
if [ "$cmd" != up ] && [ -f .loopcaps ]; then read -r GATEWAY_LOOP_CAP GATEWAY_LOOP_PER_CALLER < .loopcaps; fi
# Without them (state from before they were kept), down and ps still work;
# loopload refuses 0.
[ "$cmd" = up ] || : "${GATEWAY_LOOP_CAP:=0}" "${GATEWAY_LOOP_PER_CALLER:=0}"
export GATEWAY_LOOP_CAP GATEWAY_LOOP_PER_CALLER
case $TEE:$cmd in tdx:up|tdx:client|tdx:isolation|tdx:load|tdx:wide|tdx:compare|tdx:gwload)
  [ -S /var/run/dstack.sock ] || { echo "no /var/run/dstack.sock: refusing to run without the real TEE" >&2; exit 1; }
esac
case $cmd in
up)
  case ${1:-} in mock|real) ;; *) echo "up mock|real" >&2; exit 2;; esac
  # Replacing a container drops its log, and with it what scan should have seen.
  [ ! -s reports/markers ] || { echo "the client has run: scan if you need to, then down" >&2; exit 1; }
  exa=$1; export EXA=$exa
  # The round first: a refused one leaves no state behind.
  case ${2:-} in
  "") round_next= ;;
  gateway)
    # The gateways verify the providers' quotes, which the mock TEE has not.
    [ $TEE = tdx ] || { echo "the gateways only on the dev machine" >&2; exit 1; }
    # routershim forwards whatever the gateways send, uncounted.
    [ "$exa" = mock ] || { echo "the gateways only with mockexa" >&2; exit 1; }
    # No default: the build under test decides them, and loopload checks them.
    case ${GATEWAY_LOOP_CAP:-}:${GATEWAY_LOOP_PER_CALLER:-} in
    *[!0-9:]*|:*|*:|*:*:*) echo "up mock gateway: set GATEWAY_LOOP_CAP (> 0) and GATEWAY_LOOP_PER_CALLER (0: none) to the caps the gateways are to run with" >&2; exit 2 ;;
    esac
    [ "$GATEWAY_LOOP_CAP" -gt 0 ] || { echo "GATEWAY_LOOP_CAP must be above 0" >&2; exit 2; }
    case ${3:-} in
    "") round_next=gateway ;;
    all) round_next="gateway all" ;;
    *) echo "up mock gateway [all]" >&2; exit 2 ;;
    esac ;;
  *) echo "up mock|real [gateway [all]]" >&2; exit 2 ;;
  esac
  if [ "$1" = real ]; then
    [ $TEE = tdx ] || { echo "the real Exa only on the dev machine" >&2; exit 1; }
    [ -f .env ] || { echo ".env is missing" >&2; exit 1; }
    echo real > .exa
  fi
  if [ -n "$round_next" ]; then
    # The tool broker's config, with room for the gateway's loops: its own cap
    # of 20 (which crowd tests) would otherwise refuse them before the
    # gateway's tool-loop cap does. Made from config.yaml, so nothing else differs.
    rm -rf broker/.config.gateway.yaml # a directory, should compose have made one in its place
    sed 's/^  maxGlobalConcurrent: 20$/  maxGlobalConcurrent: 200/' broker/config.yaml > broker/.config.gateway.yaml
    [ "$(grep -c '^  maxGlobalConcurrent: 200$' broker/.config.gateway.yaml)" = 1 ] ||
      { echo "broker/config.yaml has no maxGlobalConcurrent: 20 to raise" >&2; exit 1; }
    echo "$round_next" > .round; echo "$GATEWAY_LOOP_CAP $GATEWAY_LOOP_PER_CALLER" > .loopcaps
    echo "tool-loop caps: $GATEWAY_LOOP_CAP at once, $GATEWAY_LOOP_PER_CALLER per caller"
  else rm -f .round .loopcaps; fi
  mkdir -p reports; chmod 777 reports # the client runs as nobody
  for i in broker tool-server file-parser mockexa tee-tool-client hardhat-contract; do
    docker image inspect --format "$i: {{index .Config.Labels \"source\"}}" $i:dev
  done
  [ -z "$(round)" ] || for i in gateway gateway-main; do
    docker image inspect --format "$i: {{index .Config.Labels \"source\"}}" $i:dev
  done
  echo "broker GOMEMLIMIT: $BROKER_GOMEMLIMIT"; echo "$BROKER_GOMEMLIMIT" > .gomemlimit
  dc up -d --wait --wait-timeout 600 --remove-orphans
  # Only now: had it failed, a tool-server with the real key could still run,
  # and .exa is what makes the client keep to the budget.
  echo "$exa" > .exa
  ;;
client)
  case ${1:-} in loop|loopload) [ -n "$(round)" ] || { echo "the gateways are not up: ./ctl.sh up mock gateway" >&2; exit 1; } ;; esac
  # crowd tests the tool broker's cap of 20, which the gateway round raises.
  case ${1:-} in crowd) [ -z "$(round)" ] || { echo "crowd needs the tool broker's own cap: ./ctl.sh down, then up without gateway" >&2; exit 1; } ;; esac
  ran=$(tool_runs); echo 0 > reports/tool-runs; chmod 666 reports/tool-runs
  if alltools; then dc run --rm -T -e LOOP_ALL_TOOLS=1 client "$@"; else dc run --rm -T client "$@"; fi
  case ${1:-} in accept|degraded|parse|slow|loop) forwarded "$ran" ;; esac
  [ "${1:-}" != accept ] || no_rows
  ;;
scan) . ./scan.sh ;;
isolation) . ./isolation.sh ;;
load)
  # load tests that files do not crowd out searches in the tool broker's 20.
  [ -z "$(round)" ] || { echo "load needs the tool broker's own cap: ./ctl.sh down, then up without gateway" >&2; exit 1; }
  . ./load.sh ;;
wide) . ./wide.sh ;;
gwload) . ./gwload.sh ;;
compare)
  [ -n "$(round)" ] || { echo "the gateways are not up: ./ctl.sh up mock gateway" >&2; exit 1; }
  # The sealed requests go through broker-model, whose answers to the scripted
  # error cases (X-0G-Mock-*) are not mockupstream's: the gateway repository's
  # own comparison runs those, against mockupstream directly.
  # Each pass compares main with one gateway under test, named "new": the
  # differences gwcompare expects of the build under test (its own 404 under
  # /v1/tools) are listed for that name only. Before each pass after the first,
  # a wait past the gateways' 10 s catalog cache, so that a pass does not
  # compare a cached /v1/models (headers of the answer that filled it) with a
  # fresh one.
  # A loop case (a server tool -tools names) is only checked for sanity there;
  # every other case, the file ones included, is compared with main as it is.
  # client loop checks the loop itself. ARGS go to the first pass only.
  # The worst code is kept: gwcompare's 1 is a difference, 2 a usage, transport
  # or unhealthy-gateway error, 3 a baseline with no usable answer; a failure of
  # compose itself is also non-zero, so it fails too. A * pass that ran no chat
  # or messages case counts as 2.
  gwcmp() { dc run --rm -T gwcompare -sealed-model mock-model -plain-model plain-model -no-sealed-media -no-scripted "$@"; }
  keep() { s=$?; [ $s -le $rc ] || rc=$s; }
  main=main=http://gateway-main:8080
  rc=0
  gwcmp -gateway $main -gateway new=http://gateway-off:8080 -out /reports/compare-off.json "$@" || keep
  if alltools; then
    sleep 11
    # -tools takes the server tools gwcompare has cases for: web_search and
    # web_fetch (files are not loop cases there).
    gwcmp -gateway $main -gateway new=http://gateway-new:8080 -tools-on new -tools web_search,web_fetch \
      -out /reports/compare.json || keep
  else
    echo "compare: SKIP all three tools on (not covered: up mock gateway all, with a build that has them)"
  fi
  sleep 11
  gwcmp -gateway $main -gateway new=http://gateway-search:8080 -tools-on new -out /reports/compare-search.json || keep
  # Every model sealed (*), which turns no tool on: no unexplained difference
  # from main's * (the /v1/tools 404s are gwcompare's listed ones). Only
  # mock-model's chat and messages cases, the /v1/tools ones and /v1/models:
  # mock-model is the one model this stack can seal, and under * plain-model
  # and 0g/auto (sealed as a model, not routed) reach mockupstream through
  # routershim, and main fails them for want of a quote. For the same reason
  # gwcompare's first request, which checks that main answers at all, is for
  # mock-model here (-plain-model, the last one given, is what it asks for).
  # The names are those of the gwcompare in the image under test; a pass with
  # no chat or messages case counts as broken.
  rm -f reports/compare-star.json
  sleep 11
  gwcmp -gateway main-star=http://gateway-main-star:8080 -gateway new=http://gateway-star:8080 -plain-model mock-model \
    -run '^(chat|messages)/sealed/|^tools/|^models$' -out /reports/compare-star.json || keep
  for k in chat messages; do
    grep -q "^  \"$k/sealed/" reports/compare-star.json 2>/dev/null ||
      { echo "compare: the * pass ran no $k/sealed case" >&2; [ $rc -ge 2 ] || rc=2; }
  done
  exit $rc
  ;;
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
  # Without the overlays down -v knows only compose.yml's volumes: the rest
  # (mysql-model-data) by label.
  for v in $(docker volume ls -q --filter label=com.docker.compose.project=tee-tool); do docker volume rm "$v" >/dev/null || true; done
  [ -z "$(ours)" ] || { echo "containers are still there: run down again" >&2; exit 1; }
  # No container is left: the state files go even if a volume stays.
  rm -rf broker/.config.gateway.yaml; rm -f .exa .gomemlimit .round .loopcaps .scan.* .load* .wide* .gwload reports/markers reports/urls reports/tool-runs
  [ -z "$(docker volume ls -q --filter label=com.docker.compose.project=tee-tool)" ] || { echo "volumes are still there: run down again" >&2; exit 1; }
  ;;
*) sed -n '2,20p' "$0"; exit 2 ;;
esac
