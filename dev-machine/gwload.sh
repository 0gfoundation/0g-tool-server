# Sourced by ctl.sh, with the gateways up. Runs client loopload with a growing
# number of tool loops in flight on gateway-search (Web Search only, the first
# release's setting) and samples memory meanwhile, with docker stats: the
# gateway has no shell. The client runs on the same CPUs. By default: at the
# gateway's tool-loop cap, just past it, and well past it (8 10 50 100 for a
# cap of 8). GWLOAD_SIZE=B pads every request to B bytes (client loopload -size);
# then the levels must be given, stepped up (8 16 32 64), and they stop once
# gateway-search has reached GWLOAD_STOP_MIB (default 1536; its container is
# capped at 2560 MiB) or any service on the way has been killed for its memory
# (compose.gateway.yml's mem_limit): the report then names the level reached.
[ -n "$(round)" ] || { echo "the gateways are not up: ./ctl.sh up mock gateway" >&2; exit 1; }
c=$GATEWAY_LOOP_CAP
[ "$c" -gt 0 ] || { echo "gwload: the tool-loop cap is not known: ./ctl.sh up mock gateway again" >&2; exit 1; }
size=${GWLOAD_SIZE:-0} stop=${GWLOAD_STOP_MIB:-1536}
case $size$stop in *[!0-9]*) echo "gwload: GWLOAD_SIZE and GWLOAD_STOP_MIB are numbers" >&2; exit 1 ;; esac
# With large requests, name the levels (stepped up): the defaults start at the cap.
[ "$size" = 0 ] || [ $# -gt 0 ] || { echo "gwload: with GWLOAD_SIZE, give the levels, stepped up (8 16 32 64)" >&2; exit 1; }
[ $# -gt 0 ] || set -- "$c" $((c + 2)) $((c + 42)) $((c + 92))
# The services sampled, in this order in every report line: the four with a
# mem_limit (compose.gateway.yml; one over it is killed, no restart policy
# here), then the tool broker, which has none. Not sampled: tool-server and
# mockexa, which see only the search.
names="gateway-search routershim broker-model mockupstream broker"
limited="gateway-search:2560 routershim:512 broker-model:1024 mockupstream:768"
ids=
for s in $names; do
  id=$(dc ps -q "$s")
  [ -n "$id" ] || { echo "gwload: $s is not running" >&2; exit 1; }
  ids="$ids $id"
done
mem() { # MiB now of each of ids, in their order, in one call
  # shellcheck disable=SC2086
  docker stats --no-stream --no-trunc --format '{{.ID}} {{.MemUsage}}' $ids |
    awk -v ids="$ids" '{v=$2; u=v; gsub(/[0-9.]/,"",u); gsub(/[A-Za-z]/,"",v); m[$1]=int(u=="GiB" ? v*1024 : u=="MiB" ? v : 1)}
      END {n=split(ids, want, " "); out=""; for (i=1; i<=n; i++) {if (!(want[i] in m)) exit; out=out (i>1?" ":"") m[want[i]]}; print out}'
}
# The limits in force, as docker stats sees them: a host that drops them
# (dockerd only warns) would leave the machine unprotected.
for e in $limited; do
  lim=$(docker stats --no-stream --format '{{.MemUsage}}' "$(dc ps -q "${e%%:*}")" | awk '{v=$3; u=v; gsub(/[0-9.]/,"",u); gsub(/[A-Za-z]/,"",v); print int(u=="GiB" ? v*1024 : u=="MiB" ? v : 0)}')
  [ "$lim" = "${e#*:}" ] || { echo "gwload: ${e%%:*}'s memory limit is ${lim:-unknown} MiB, not ${e#*:}: not running" >&2; exit 1; }
done
running() { # how many of ids are still running
  # shellcheck disable=SC2086
  set -- $ids
  f=
  for id; do f="$f --filter id=$id"; done
  # shellcheck disable=SC2086
  docker ps -q --no-trunc --filter status=running $f | wc -l
}
# The gateway's own ceiling on sealed requests (-max-inflight, derived from
# its CPUs and memory limit unless set): the levels must stay below it, or
# that cap, not the tool loop's, refuses the excess.
mi=$(dc logs --no-color gateway-search 2>/dev/null | sed -n 's/.*"\{0,1\}max_inflight"\{0,1\}[:=]\([0-9-]*\).*/\1/p' | tail -1)
echo "gateway-search: max_inflight ${mi:-unknown}; tool-loop caps as configured: $GATEWAY_LOOP_CAP at once, $GATEWAY_LOOP_PER_CALLER per caller; each request ${size} bytes (0: small)"
case $mi in ''|*[!0-9]*) echo "gwload: gateway-search's max_inflight is not in its log" >&2; exit 1 ;; esac
# The brokers' own caps, as each running broker logged them at its start
# (not the config files, which a broker started earlier may not have read):
# above the gateway's tool-loop cap, or they refuse loops first.
cap_of() { dc exec -T "$1" sh -c 'cat /app/logs/inference.log.*' 2>/dev/null | sed -n 's/.*Concurrency limits: global=\([0-9]*\),.*/\1/p' | tail -1; }
tb=$(cap_of broker) mb=$(cap_of broker-model)
echo "broker caps, as the brokers logged them: tool broker ${tb:-unknown}, model broker ${mb:-unknown}"
case $tb in ''|*[!0-9]*) echo "gwload: the tool broker's cap is not in its log" >&2; exit 1 ;; esac
case $mb in ''|*[!0-9]*) echo "gwload: the model broker's cap is not in its log" >&2; exit 1 ;; esac
# Loops past the tool-loop cap are refused by the gateway, so the brokers see
# at most that many at once.
[ "$GATEWAY_LOOP_CAP" -lt "$tb" ] && [ "$GATEWAY_LOOP_CAP" -lt "$mb" ] ||
  { echo "gwload: the tool-loop cap $GATEWAY_LOOP_CAP is not below the brokers' caps ($tb, $mb)" >&2; exit 1; }
for n; do
  case $n in ''|0*|*[!0-9]*) echo "gwload: $n is not a number of loops" >&2; exit 1 ;; esac
  [ "$n" -lt "$mi" ] || { echo "gwload: $n loops is not below the gateway's max_inflight $mi" >&2; exit 1; }
done
missed=0
for n; do
  dc run --rm -T -e GATEWAY_URL=http://gateway-search:8080 client loopload -calls "$n" -for 20s -size "$size" > .gwload & run=$!
  peak= k=0
  while kill -0 $run 2>/dev/null; do
    s=$(mem || true)
    [ -n "$s" ] || { sleep 1; continue; } # a failed sample: not counted
    peak=$(echo "$peak|$s" | awk -F'|' '{n=split($2, b, " "); split($1, a, " "); o=""; for (i=1; i<=n; i++) o=o (i>1?" ":"") (a[i]+0 > b[i]+0 ? a[i] : b[i]); print o}')
    k=$((k + 1))
  done
  wait $run || { cat .gwload; rm -f .gwload; exit 1; }
  cat .gwload
  ! grep -q "^GOAL MISSED" .gwload || missed=1
  [ $k -gt 0 ] || { echo "gwload: no memory sample" >&2; missed=1; }
  echo "  memory at most, MiB ($k docker stats samples): $(echo "$names|$peak" | awk -F'|' '{n=split($1, a, " "); split($2, b, " "); o=""; for (i=1; i<=n; i++) o=o (i>1?", ":"") a[i] " " b[i]; print o}')"
  [ "$(running)" -eq "$(echo $names | wc -w)" ] ||
    { echo "gwload: a service is no longer running (over its mem_limit?): ./ctl.sh ps; the higher levels not run" >&2; missed=1; break; }
  g=${peak%% *}
  [ "${g:-0}" -lt "$stop" ] || { echo "gwload: gateway-search reached $g MiB (GWLOAD_STOP_MIB $stop): the higher levels not run"; break; }
done
rm -f .gwload
[ $missed = 0 ] || { echo "gwload: GOAL MISSED above"; exit 1; }
