# Sourced by ctl.sh. Sealed requests of 8 MB that the broker must refuse
# without decoding their bulk (contract 3.1): past 16384 top-level members, and
# a long sealed_fields. Each kind runs on its own, on a broker just restarted
# (memory a kind before left would hide the next one's), while the broker's
# memory is sampled (processes, tmpfs and kernel, without the page cache, as
# load.sh). It restarts the broker three times: run nothing else meanwhile.
# Pass: each refused kind answers within twice the baseline's median plus
# 100 ms, the baseline being one string member of the same size, and the
# broker holds at most 50 MiB more than before it. The time of fields is only
# reported: refusing it takes time in step with its names, a known issue
# (contract 3.2); its memory is still checked.
mem() { # the broker's memory, in MiB: the most of 5 samples over 2 seconds
  dc exec -T broker sh -c 'm=0; for i in 1 2 3 4 5; do
      a=$(awk "/^(anon|shmem|kernel) /{s+=\$2} END{print s}" /sys/fs/cgroup/memory.stat); [ "$a" -le $m ] || m=$a; sleep 0.4
    done; echo $((m / 1048576))'
}
tok=/tmp/wide-stop.$$
peak() { # samples the broker until the stop file appears; writes the most, in MiB
  dc exec -T broker sh -c "m=0
    while [ ! -e $tok ]; do
      a=\$(awk '/^(anon|shmem|kernel) /{s+=\$2} END{print s}' /sys/fs/cgroup/memory.stat); [ \"\$a\" -le \$m ] || m=\$a; sleep 0.1
    done; rm -f $tok; [ \$m -gt 0 ] || { echo 'no memory sample' >&2; exit 1; }; echo \$((m / 1048576))"
}
stop() {
  if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then dc exec -T broker touch $tok 2>/dev/null || true; wait "$p" 2>/dev/null || true; fi
  rm -f .wide .wide-peak
}
p=; failed=0; trap stop EXIT; trap 'exit 1' HUP INT TERM
fresh() { # restarts the broker and waits until it answers
  dc restart broker >/dev/null || { echo "FAIL  the broker did not restart"; exit 1; }; i=0
  until dc exec -T broker wget -q -O /dev/null http://127.0.0.1:3080/v1/e2ee/pubkey 2>/dev/null; do
    i=$((i + 1)); [ $i -le 120 ] || { echo "FAIL  the broker did not come back"; exit 1; }; sleep 1
  done
}
for kind in baseline members fields; do
  fresh; sleep 5 # let it settle
  before=$(mem)
  peak > .wide-peak & p=$!
  sleep 1
  ok=1; dc run --rm -T client wide -case $kind > .wide || ok=0
  dc exec -T broker touch $tok
  wait $p || { p=; echo "FAIL  no memory sample of the broker"; exit 1; }; p=
  grep -v '^median_ms ' .wide || true
  [ $ok = 1 ] || failed=1
  ms=$(awk '/^median_ms /{print $2}' .wide); top=$(cat .wide-peak)
  [ -n "$ms" ] || { echo "FAIL  $kind: no time measured"; failed=1; continue; }
  echo "  $kind: median $ms ms; broker memory $before MiB before, at most $top MiB (+$((top - before)))"
  if [ $kind = baseline ]; then [ $ok = 0 ] || base=$ms; continue; fi
  [ -n "${base:-}" ] || { echo "FAIL  $kind: no baseline to compare with"; failed=1; continue; }
  if [ "$ms" -le $((2 * base + 100)) ]; then :
  elif [ $kind = fields ]; then echo "NOTE  fields: $ms ms, over twice the baseline's $base ms plus 100: known, contract 3.2"
  else echo "FAIL  $kind: $ms ms, over twice the baseline's $base ms plus 100"; failed=1; fi
  [ "$top" -le $((before + 50)) ] || { echo "FAIL  $kind: the broker grew by $((top - before)) MiB, over 50"; failed=1; }
done
rm -f .wide .wide-peak
[ $failed = 0 ] || { echo "wide: some kinds failed (above)"; exit 1; }
echo "wide: passed"
