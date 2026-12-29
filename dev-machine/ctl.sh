#!/bin/sh
# Runs the stack. Same script on the Mac and on the dev machine (BusyBox sh).
#   ./ctl.sh up mock|real [gateway [all]|monitor-off]   start, with mock Exa or the real one
#                           (not on a Mac); gateway adds five gateways (dev machine
#                           only), all a sixth with more tools on (a build
#                           that has them), with GATEWAY_LOOP_CAP and
#                           GATEWAY_LOOP_PER_CALLER, the gateways' tool-loop caps
#                           (0: no per-caller cap); BROKER_GOMEMLIMIT=700MiB gives the
#                           broker a Go memory limit
#   ./ctl.sh compare ARGS   gwcompare: main and the new gateway's settings
#                           (tools off, Web Search, gateway-new's when up) and both
#                           with *; ARGS (such as -run) only for the first pass
#   ./ctl.sh gwload [N...]  N tool loops in flight (Web Search only), and memory
#   ./ctl.sh client ARGS    run the test client in the stack's network
#   ./ctl.sh scan [WORD...] search all logs and MySQL for what the client sent
#   ./ctl.sh isolation      check that file-parser has no network, and restarts
#   ./ctl.sh load [N...]    N large files in flight: other tools and memory
#   ./ctl.sh wide           8 MB sealed requests refused undecoded: time, memory
#   ./ctl.sh edge           the broker's refusals, deadlines and attribution (also
#                           with monitor-off), with the usage table locked, with
#                           tool-server paused, after idle connections, and
#                           stopped with usage not yet written
#   ./ctl.sh edge-nginx     the same broker behind its nginx.tool.conf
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
# monitor-off: the tool broker with monitor.enable false (.monitor, kept from up).
monitor() { [ "$(cat .monitor 2>/dev/null)" = off ] && echo "-f compose.monitor-off.yml"; }
dc() { docker compose -f compose.yml -f $tee -f compose.$exa-exa.yml $(round) $(monitor) "$@"; }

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
# locked: within 10 s, MySQL shows hourly_usage_stat in use (the LOCK TABLES
# session started in the background has taken it).
locked() {
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    [ -z "$(dc exec -T mysql mysql -h127.0.0.1 -uroot -p123456 -N -e "SHOW OPEN TABLES FROM provider WHERE \`Table\`='hourly_usage_stat' AND In_use>0" 2>/dev/null)" ] || return 0
    sleep 1
  done
  return 1
}
# usage_sum: the searches hourly_usage_stat has counted. Searches only: the
# file parses the suites end with are counted too, and file-parser runs them,
# not tool-server.
usage_sum() { dc exec -T -e MYSQL_PWD=123456 mysql mysql -uroot -N -e "SELECT COALESCE(SUM(request_count), 0) FROM provider.hourly_usage_stat WHERE model = 'web-search'"; }
# usage_settled: usage_sum once it holds over a flush (5 s), so the calls just
# before are in it; at most 30 s.
usage_settled() {
  prev=$(usage_sum) || return 1
  for _ in 1 2 3 4 5; do
    sleep 6; cur=$(usage_sum) || return 1
    [ "$cur" != "$prev" ] || { echo "$cur"; return 0; }
    prev=$cur
  done
  return 1
}
# stalled: broker_tool_usage_write_failures_total{outcome="stalled"}, read with
# the test metrics reader's token (monitor on only).
stalled() { dc run --rm -T client usage-metrics | awk '$1 == "stalled" {print $2; f=1} END {exit !f}'; }
# lock_case [ARGS]: hourly_usage_stat locked for 75 s (so the write it blocks
# waits over 30 s even on a slow machine) (it must outlast the
# client: checked) while 30 searches in a row (more than the 20 places), then
# 2 x 10 run (client edge-latency, ARGS before it). A slow database must hold
# neither a result nor a place. Then, unlocked: every call counted once, and,
# as the write waited over 30 s, the stall logged and (monitor on) counted.
lock_case() {
  lrc=0
  lsince=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  lbefore=$(usage_settled) || { echo "FAIL  hourly_usage_stat did not settle, or cannot query MySQL"; return 1; }
  lruns0=$(tool_runs)
  lmon=on; [ "$(cat .monitor 2>/dev/null)" = off ] && lmon=off
  if [ $lmon = on ]; then lstalled0=$(stalled) || { echo "FAIL  cannot read the broker's /metrics"; lrc=1; lstalled0=; }; fi
  dc exec -T mysql mysql -h127.0.0.1 -uroot -p123456 provider -e "LOCK TABLES hourly_usage_stat WRITE; SELECT SLEEP(75); UNLOCK TABLES;" >/dev/null 2>&1 &
  llock=$!
  if locked; then dc run --rm -T "$@" client edge-latency -n 10 || lrc=1
  else echo "FAIL  the usage table never showed as locked: not covered"; lrc=1; fi
  kill -0 $llock 2>/dev/null || { echo "FAIL  the usage table was unlocked before the searches ended: not covered"; lrc=1; }
  wait $llock || { echo "FAIL  the usage table was not locked"; lrc=1; }
  # The waiting write ends on unlock, the rest within the next 5 s flush; then two
  # further flushes, so a row counted twice would show.
  lran=$(($(tool_runs) - lruns0))
  for _ in $(seq 20); do lafter=$(usage_sum) && [ $((lafter - lbefore)) -ge $lran ] && break; sleep 1; done
  sleep 11; lafter=$(usage_sum) || { echo "FAIL  cannot query MySQL"; return 1; }
  if [ $lran -gt 0 ] && [ $((lafter - lbefore)) = $lran ]; then echo "PASS  unlocked: hourly_usage_stat counts the $lran searches once each"
  else echo "FAIL  unlocked: hourly_usage_stat counts $((lafter - lbefore)) searches, tool-server ran $lran"; lrc=1; fi
  llog=$(dc logs --no-color --since "$lsince" broker 2>/dev/null || true)
  lwaited=$(printf '%s\n' "$llog" | grep -c 'reconciliation write has waited over 30s' || true)
  lended=$(printf '%s\n' "$llog" | grep -c 'reconciliation write stalled over .* has ended' || true)
  if [ "$lwaited" -ge 1 ] && [ "$lended" -ge 1 ]; then echo "PASS  the broker logged the stalled write ($lwaited) and its end ($lended)"
  else echo "FAIL  the broker logged the stalled write $lwaited times and its end $lended times, want both"; lrc=1; fi
  if [ $lmon = on ] && [ -n "$lstalled0" ]; then
    lstalled1=$(stalled) || { echo "FAIL  cannot read the broker's /metrics"; return 1; }
    if awk -v a="$lstalled0" -v b="$lstalled1" 'BEGIN {exit !(b >= a + 1)}'; then echo "PASS  outcome=\"stalled\" rose from $lstalled0 to $lstalled1"
    else echo "FAIL  outcome=\"stalled\" went from $lstalled0 to $lstalled1, want a rise"; lrc=1; fi
  fi
  return $lrc
}
# stop_case: the broker stopped as a deploy stops it (docker stop: SIGTERM,
# then SIGKILL at its stop_grace_period of 40 s) right after a search it has not
# written yet (it writes usage every 5 s): shutdown must write it. Shown, not
# inferred, from MySQL's general log (same host clock as the broker's log):
# no write to hourly_usage_stat from the search until 50 ms before this stop's
# "Shutting down server" line (the usage was still in memory; 50 ms as the log
# line's timestamp is taken a little late), and one from then on. A periodic
# write before that is tried again, at most 5 times; one that starts within
# those 50 ms would pass without shutdown writing (rare). Then: every search
# counted once, exit 0 within the grace, no usage logged as dropped, and the
# same container started again.
stop_dropped() { dc logs --no-color broker 2>/dev/null | grep -c -e 'reconciliation row dropped' -e 'did not finish in .* at shutdown' || true; }
stop_sql() { dc exec -T -e MYSQL_PWD=123456 mysql mysql -uroot -N -e "$1"; }
stop_restore() {
  stop_sql "SET GLOBAL general_log = 'OFF'; TRUNCATE mysql.general_log; SET GLOBAL log_output = 'FILE'" >/dev/null 2>&1 || true
  dc start broker >/dev/null 2>&1 || true
  dc up -d --wait --no-recreate broker >/dev/null 2>&1
}
stop_case() {
  sid=$(dc ps -q broker) && [ -n "$sid" ] || { echo "FAIL  the broker is not running"; return 1; }
  [ "$(docker inspect -f '{{.Config.StopTimeout}}' "$sid")" = 40 ] || { echo "FAIL  the broker's stop timeout is not 40 s"; return 1; }
  sbefore=$(usage_settled) || { echo "FAIL  hourly_usage_stat did not settle, or cannot query MySQL"; return 1; }
  sruns0=$(tool_runs)
  sdropped0=$(stop_dropped)
  trap 'stop_restore' EXIT
  trap 'stop_restore; exit 130' INT TERM
  writes="CONVERT(argument USING utf8mb4) LIKE '%hourly_usage_stat%' AND command_type IN ('Execute', 'Query') AND CONVERT(argument USING utf8mb4) NOT LIKE 'SELECT%'"
  sresult=uncovered
  for stry in 1 2 3 4 5; do
    stop_sql "SET GLOBAL log_output = 'TABLE'; TRUNCATE mysql.general_log; SET GLOBAL general_log = 'ON'" || { echo "FAIL  cannot turn on MySQL's general log"; sresult=error; break; }
    dc run --rm -T client search >/dev/null || { echo "FAIL  a search before the stop failed"; sresult=error; break; }
    slines0=$(docker logs "$sid" 2>&1 | grep -c 'Shutting down server' || true)
    sstart=$(date +%s)
    docker stop "$sid" >/dev/null || { echo "FAIL  docker stop broker"; sresult=error; break; }
    stook=$(($(date +%s) - sstart))
    stop_sql "SET GLOBAL general_log = 'OFF'" || { echo "FAIL  cannot turn off MySQL's general log"; sresult=error; break; }
    sexit=$(docker inspect -f '{{.State.ExitCode}}' "$sid")
    # docker logs, not compose: Compose 2.26 starts each line with an escape.
    slog=$(docker logs -t "$sid" 2>&1 | grep 'Shutting down server' || true)
    slines=$(printf '%s\n' "$slog" | grep -c 'Shutting down server' || true)
    sdown=$(printf '%s\n' "$slog" | tail -n 1 | awk '{print $1}' | sed 's/Z$//' | cut -c1-26 | tr T ' ')
    if [ "$sexit" != 0 ] || [ "$slines" -le "$slines0" ]; then
      echo "FAIL  the broker stopped with exit code $sexit after ${stook} s (137: killed at the 40 s grace), shutdown lines $slines0 -> $slines"
      sresult=error; break
    fi
    searly=$(stop_sql "SET time_zone = '+00:00'; SELECT COUNT(*) FROM mysql.general_log WHERE $writes AND event_time < TIMESTAMP('$sdown') - INTERVAL 50000 MICROSECOND") || { echo "FAIL  cannot read MySQL's general log"; sresult=error; break; }
    slate=$(stop_sql "SET time_zone = '+00:00'; SELECT COUNT(*) FROM mysql.general_log WHERE $writes AND event_time >= TIMESTAMP('$sdown') - INTERVAL 50000 MICROSECOND") || { echo "FAIL  cannot read MySQL's general log"; sresult=error; break; }
    dc start broker >/dev/null 2>&1; dc up -d --wait --no-recreate broker >/dev/null 2>&1 || { echo "FAIL  the broker did not start again"; sresult=error; break; }
    if [ "$searly" -gt 0 ]; then echo "       try $stry: a periodic write took the usage before the stop; again"; continue; fi
    if [ "$slate" -gt 0 ]; then sresult=covered; else sresult=unwritten; fi
    break
  done
  stop_restore || { trap - EXIT INT TERM; echo "FAIL  the broker did not start again"; return 1; }
  trap - EXIT INT TERM
  src=0
  case $sresult in
  covered) echo "PASS  the broker exited 0 in ${stook} s and wrote the usage at shutdown ($slate write statements after its 'Shutting down server')" ;;
  unwritten) echo "FAIL  the usage was not written before the stop, and shutdown wrote nothing"; src=1 ;;
  uncovered) echo "FAIL  in 5 stops, a periodic write always took the usage first: not covered"; src=1 ;;
  *) src=1 ;;
  esac
  sran=$(($(tool_runs) - sruns0))
  safter=$(usage_settled) || { echo "FAIL  hourly_usage_stat did not settle, or cannot query MySQL"; return 1; }
  if [ $sran -gt 0 ] && [ $((safter - sbefore)) = $sran ]; then echo "PASS  after the stops, hourly_usage_stat counts the $sran searches once each"
  else echo "FAIL  after the stops, hourly_usage_stat counts $((safter - sbefore)) searches, tool-server ran $sran"; src=1; fi
  sdropped=$(($(stop_dropped) - sdropped0))
  if [ "$sdropped" = 0 ]; then echo "PASS  the broker logged no usage dropped at shutdown"
  else echo "FAIL  the broker logged $sdropped lines of usage dropped at shutdown"; src=1; fi
  return $src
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
*:client|*:scan|*:isolation|*:load|*:wide|*:edge|*:edge-nginx|*:compare|*:gwload) echo "nothing is up: ./ctl.sh up mock|real" >&2; exit 1 ;;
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
# gateway-new's tools (up mock gateway all), kept from up like the caps:
# GATEWAY_ALL_TOOLS, such as tool:web_search,tool:web_fetch,tool:datetime for a
# build without File Parse.
if [ "$cmd" != up ] && [ -f .alltools ]; then GATEWAY_ALL_TOOLS=$(cat .alltools); fi
alltools_given=${GATEWAY_ALL_TOOLS:-}
export GATEWAY_ALL_TOOLS=${GATEWAY_ALL_TOOLS:-} # no default: up ... all requires it
# The tools as the client and gwcompare name them: web_search,web_fetch,...
alltools_names() { echo "$GATEWAY_ALL_TOOLS" | sed 's/tool://g'; }
case $TEE:$cmd in tdx:up|tdx:client|tdx:isolation|tdx:load|tdx:wide|tdx:edge|tdx:edge-nginx|tdx:compare|tdx:gwload)
  [ -S /var/run/dstack.sock ] || { echo "no /var/run/dstack.sock: refusing to run without the real TEE" >&2; exit 1; }
esac
case $cmd in
up)
  case ${1:-} in mock|real) ;; *) echo "up mock|real" >&2; exit 2;; esac
  # Replacing a container drops its log, and with it what scan should have seen.
  [ ! -s reports/markers ] || { echo "the client has run: scan if you need to, then down" >&2; exit 1; }
  exa=$1; export EXA=$exa
  # The round first: a refused one leaves no state behind.
  monitor_next=on
  case ${2:-} in
  "") round_next= ;;
  monitor-off)
    [ "$exa" = mock ] || { echo "monitor-off only with mockexa" >&2; exit 1; }
    round_next= monitor_next=off ;;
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
  *) echo "up mock|real [gateway [all]|monitor-off]" >&2; exit 2 ;;
  esac
  if [ "$1" = real ]; then
    [ $TEE = tdx ] || { echo "the real Exa only on the dev machine" >&2; exit 1; }
    [ -f .env ] || { echo ".env is missing" >&2; exit 1; }
    echo real > .exa
  fi
  if [ "$round_next" = "gateway all" ]; then
    # No default: which tools a build has depends on the build.
    [ -n "$alltools_given" ] || { echo "up mock gateway all needs GATEWAY_ALL_TOOLS, such as tool:web_search,tool:web_fetch,tool:datetime" >&2; exit 2; }
    # Web Search first, the others the gateway knows: the client sends the
    # cases with no other tool to gateway-new too.
    case $GATEWAY_ALL_TOOLS in *[!a-z_:,]*|*,,*|*,) echo "GATEWAY_ALL_TOOLS: tool:NAME entries, comma separated, no spaces" >&2; exit 2 ;; esac
    case ,$GATEWAY_ALL_TOOLS, in ,tool:web_search,*) ;; *)
      echo "GATEWAY_ALL_TOOLS: tool:web_search first, then any of tool:web_fetch, tool:file_parse, tool:datetime" >&2; exit 2 ;; esac
    for t in $(echo "$GATEWAY_ALL_TOOLS" | tr , ' '); do
      case ,$GATEWAY_ALL_TOOLS, in *,$t,$t,*|*,$t,*,$t,*) echo "GATEWAY_ALL_TOOLS: $t twice" >&2; exit 2 ;; esac
      case $t in tool:web_search|tool:web_fetch|tool:file_parse|tool:datetime) ;; *)
        echo "GATEWAY_ALL_TOOLS: $t is not a tool:NAME this harness knows" >&2; exit 2 ;; esac
    done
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
    echo "$GATEWAY_ALL_TOOLS" > .alltools
    [ "$round_next" != "gateway all" ] || echo "gateway-new tools: $GATEWAY_ALL_TOOLS"
    echo "tool-loop caps: $GATEWAY_LOOP_CAP at once, $GATEWAY_LOOP_PER_CALLER per caller"
  else rm -f .round .loopcaps .alltools; fi
  if [ $monitor_next = off ]; then
    rm -rf broker/.config.monitor-off.yaml
    sed '/^monitor:$/,/^[^ ]/s/^  enable: true$/  enable: false/' broker/config.yaml > broker/.config.monitor-off.yaml
    awk '/^monitor:$/ {m=1; next} /^[^ ]/ {m=0} m && /^  enable: false$/ {n++} END {exit n != 1}' broker/.config.monitor-off.yaml ||
      { echo "broker/config.yaml has no monitor enable: true to turn off" >&2; exit 1; }
    echo off > .monitor; echo "broker monitor.enable: false"
  else rm -f .monitor; fi
  mkdir -p reports; chmod 777 reports # the client runs as nobody
  for i in broker tool-server tool-server-mockexa file-parser mockexa tee-tool-client hardhat-contract; do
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
  if alltools; then dc run --rm -T -e LOOP_TOOLS="$(alltools_names)" client "$@"; else dc run --rm -T client "$@"; fi
  case ${1:-} in accept|degraded|parse|slow|loop) forwarded "$ran" ;; esac
  [ "${1:-}" != accept ] || no_rows
  ;;
edge)
  # The tool broker's own cap of 20 and file cap of 8, which the gateway round raises.
  [ -z "$(round)" ] || { echo "edge needs the tool broker's own caps: ./ctl.sh down, then up mock [monitor-off]" >&2; exit 1; }
  [ "$exa" = mock ] || { echo "edge needs mockexa" >&2; exit 1; }
  echo "broker monitor.enable: $( [ "$(cat .monitor 2>/dev/null)" = off ] && echo false || echo true)"
  rc=0
  ran=$(tool_runs); echo 0 > reports/tool-runs; chmod 666 reports/tool-runs
  dc run --rm -T client edge || rc=1
  # The refused calls reached no tool-server; the answered ones did.
  forwarded "$ran" || rc=1
  # The usage table locked: see lock_case.
  lock_case || rc=1
  # tool-server paused: a call ends at the broker's 50 s bound, and one whose
  # caller hangs up is cancelled and logged once.
  # The 50 s is the tool call's own bound and also config.yaml's providerHttp
  # timeouts (50 s, as deployed), so this checks what a caller gets, not which
  # of the two gave it.
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  trap 'dc unpause tool-server >/dev/null 2>&1 || true' EXIT
  trap 'dc unpause tool-server >/dev/null 2>&1 || true; exit 130' INT TERM
  dc pause tool-server >/dev/null
  dc run --rm -T client edge-hang || rc=1
  dc unpause tool-server >/dev/null; trap - EXIT INT TERM
  # Once: the hang-up's own line, and no other line about a cancelled call
  # (an error passed up would be logged again by the proxy).
  log=$(dc logs --no-color --since "$since" broker 2>/dev/null || true)
  hung=$(printf '%s\n' "$log" | grep -c 'call tool server: caller disconnected' || true)
  cancelled=$(printf '%s\n' "$log" | grep -c 'context canceled' || true)
  if [ "$hung" = 1 ] && [ "$cancelled" = 0 ]; then echo "PASS  the broker logged the hang-up once"
  else echo "FAIL  the broker logged the hang-up $hung times and 'context canceled' $cancelled times, want 1 and 0"; rc=1; fi
  # After idle connections: the broker drops its own after 30 s, before tool-server's
  # 60 s. Counted in the broker's network namespace: its connections to
  # tool-server's port 8080 (1F90), open (01) just after a search, none 35 s on.
  to_tool() {
    tcp=$(docker run --rm --network "container:$(dc ps -q broker)" nginx:1.27-alpine cat /proc/net/tcp /proc/net/tcp6 2>/dev/null) || true
    [ -n "$tcp" ] || { echo unreadable; return; }
    printf '%s\n' "$tcp" | awk '$3 ~ /:1F90$/ && $4 == "01" {n++} END {print n+0}'
  }
  dc run --rm -T client search >/dev/null || rc=1
  open_now=$(to_tool); sleep 35; open_later=$(to_tool)
  if [ "$open_now" != unreadable ] && [ "$open_now" -gt 0 ] && [ "$open_later" = 0 ]; then echo "PASS  the broker's idle connections to tool-server: $open_now, none after 35 s"
  else echo "FAIL  the broker's connections to tool-server: $open_now after a search, $open_later 35 s on, want some and none"; rc=1; fi
  # And searches after idle gaps still answer (a smoke check: Go also drops a
  # connection the peer has closed).
  dc run --rm -T client edge-idle || rc=1
  # Last: it restarts the broker.
  stop_case || rc=1
  exit $rc
  ;;
edge-nginx)
  [ -z "$(round)" ] || { echo "edge-nginx needs the tool broker's own caps: ./ctl.sh down, then up mock" >&2; exit 1; }
  [ "$exa" = mock ] || { echo "edge-nginx needs mockexa" >&2; exit 1; }
  [ -f broker/nginx.tool.conf ] || { echo "no broker/nginx.tool.conf: this broker commit has none (build.sh)" >&2; exit 1; }
  # Recreated: nginx resolves the broker once, and edge restarts the broker.
  dc --profile nginx up -d --wait --force-recreate nginx-tool
  rc=0
  # From a network nginx.tool.conf treats as outside: its public routes only.
  dc --profile nginx run --rm -T -e NGINX_URL=http://nginx-tool:80 client-outside edge-public || rc=1
  dc run --rm -T client edge-nginx || rc=1
  # /stub_status: refused from outside (edge-public above), served inside nginx's
  # own container.
  if dc --profile nginx exec -T nginx-tool wget -q -O - http://127.0.0.1/stub_status 2>/dev/null | grep -q '^Active connections'; then
    echo "PASS  /stub_status from inside nginx's container"
  else echo "FAIL  /stub_status not served inside nginx's container"; rc=1; fi
  # The usage table locked again, the searches through nginx, which opens a
  # connection to the broker for each request (no upstream keepalive).
  lock_case -e BROKER_URL=http://nginx-tool:80 || rc=1
  exit $rc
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
    # -tools takes the server tools gwcompare has cases for, of those on: web_search,
    # web_fetch and datetime (files are not loop cases there).
    gwcmp -gateway $main -gateway new=http://gateway-new:8080 -tools-on new -tools "$(alltools_names | sed 's/,file_parse//; s/file_parse,//')" \
      -out /reports/compare.json || keep
  else
    echo "compare: SKIP gateway-new's tools (not covered: up mock gateway all, with a build that has them)"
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
  rm -rf broker/.config.gateway.yaml broker/.config.monitor-off.yaml; rm -f .exa .gomemlimit .monitor .round .loopcaps .alltools .scan.* .load* .wide* .gwload reports/markers reports/urls reports/tool-runs
  [ -z "$(docker volume ls -q --filter label=com.docker.compose.project=tee-tool)" ] || { echo "volumes are still there: run down again" >&2; exit 1; }
  ;;
*) sed -n '2,20p' "$0"; exit 2 ;;
esac
