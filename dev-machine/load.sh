# Sourced by ctl.sh. Runs client load with a growing number of files and samples
# memory meanwhile: processes, tmpfs and kernel, without the page cache.
[ $# -gt 0 ] || set -- 0 4 8 16 20 24
sample() { # service: writes the most it held, in MiB
  dc exec -T "$1" sh -c 'm=0; end=$(($(date +%s) + 17))
    while [ $(date +%s) -lt $end ]; do
      a=$(awk "/^(anon|shmem|kernel) /{s+=\$2} END{print s}" /sys/fs/cgroup/memory.stat); [ "$a" -le $m ] || m=$a; sleep 0.1
    done; [ $m -gt 0 ] || { echo "no memory sample" >&2; exit 1; }; echo $((m / 1048576))'
}
stop() { kill $run $b $p 2>/dev/null || true; rm -f .load .load-broker .load-parser; }
run= b= p= missed=0; trap stop EXIT; trap 'exit 1' HUP INT TERM
for files; do
  dc run --rm -T client load -files "$files" -for 20s > .load & run=$!
  sleep 3 # the client seals the file first
  sample broker > .load-broker & b=$!
  sample file-parser > .load-parser & p=$!
  # tool-server has no shell; this samples only every second or two.
  ts=0; while kill -0 $b 2>/dev/null; do
    m=$(docker stats --no-stream --format '{{.MemUsage}}' "$(dc ps -q tool-server)" | awk '{v=$1; u=v; gsub(/[0-9.]/,"",u); gsub(/[A-Za-z]/,"",v); print int(u=="GiB" ? v*1024 : u=="MiB" ? v : 1)}')
    [ "${m:-0}" -le $ts ] || ts=$m
  done
  [ $ts -gt 0 ] || { echo "FAIL  no memory sample of tool-server"; exit 1; }
  wait $b && wait $p || { echo "FAIL  no memory sample of broker or file-parser"; exit 1; }
  wait $run || { cat .load; exit 1; }
  cat .load
  ! grep -q "^GOAL MISSED" .load || missed=1
  echo "  memory at most, MiB: broker $(cat .load-broker), file-parser $(cat .load-parser); tool-server about $ts (rarely sampled)"
done
rm -f .load .load-broker .load-parser
[ $missed = 0 ] || { echo "load: searches or pages were refused while files were in flight (GOAL MISSED above)"; exit 1; }
