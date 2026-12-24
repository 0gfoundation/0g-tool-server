# Sourced by ctl.sh. file-parser reads untrusted files, so it must reach nothing.
# Every address is also tried from the broker, which must reach it: otherwise a
# failure would prove nothing.
bad=0
nothing_left || bad=1
check() { # what, expected, got
  if [ "$2" = "$3" ]; then echo "PASS  $1"; else echo "FAIL  $1: want $2, got $3"; bad=1; fi
}
# "yes" if something accepts a connection there. nc exits 0 only then.
reaches() { dc exec -T "$1" nc -z -w 3 "$2" "$3" >/dev/null 2>&1 && echo yes || echo no; }

# Interfaces that are up (a kernel may add unused tunnels to every container),
# then the number of IPv4 routes.
network() {
  dc exec -T "$1" sh -c 'for f in /sys/class/net/*/flags; do
    [ $(($(cat $f) & 1)) = 0 ] || { d=${f%/flags}; printf "%s " ${d##*/}; }
  done; echo "routes=$(($(wc -l < /proc/net/route) - 1))"'
}
check "file-parser has only the loopback interface and no route" "lo routes=0" "$(network file-parser)"
case $(network broker) in *eth0*routes=[1-9]*) ;; *) echo "FAIL  the same check sees no network in the broker"; bad=1 ;; esac
dc exec -T file-parser sh -c 'nc -l -p 9999 >/dev/null & sleep 1; nc -z -w 3 127.0.0.1 9999' ||
  { echo "FAIL  nc does not work in file-parser, so the checks below prove nothing"; bad=1; }
net=tee-tool_default
tools=$(docker inspect --format "{{(index .NetworkSettings.Networks \"$net\").IPAddress}}" "$(dc ps -q tool-server)")
for to in "tool-server $tools 8080" "the-internet 1.1.1.1 443"; do
  set -- $to
  check "the broker reaches $1" yes "$(reaches broker "$2" "$3")"
  check "file-parser does not reach $1" no "$(reaches file-parser "$2" "$3")"
done
if [ $TEE = tdx ]; then # dstack's guest agent listens on the host; a Mac has no such host
  host=$(docker network inspect --format '{{(index .IPAM.Config 0).Gateway}}' $net)
  check "the broker reaches the host" yes "$(reaches broker "$host" 8090)"
  check "file-parser does not reach the host" no "$(reaches file-parser "$host" 8090)"
fi

run() { ./ctl.sh client "$@" || bad=1; }
echo "-- file-parser stopped"; dc stop file-parser 2>/dev/null; run degraded
echo "-- file-parser started again"; dc start file-parser 2>/dev/null; sleep 2; run parse
echo "-- file-parser restarted"; nothing_left || bad=1; dc restart file-parser 2>/dev/null; sleep 2; run parse
echo "-- tool-server restarted"; dc restart tool-server 2>/dev/null; sleep 2; run parse
[ $bad = 0 ] && echo "isolation: all passed" || { echo "isolation: FAILED"; exit 1; }
