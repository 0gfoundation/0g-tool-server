# Sourced by ctl.sh. Counts the lines holding any of the words in every
# container's log, the broker's log files and MySQL (a dump of every database,
# and the raw data files, which include the binary log). Each source is read once
# and also searched for something it must hold, so a failed or empty read fails
# the scan. The words are the markers and result URLs that the client recorded
# since the last up, plus any given. Run it before any up or down: logs go with
# their containers.
[ -s reports/markers ] || { echo "no marker: run client accept or client search first" >&2; exit 2; }
markers=$(cat reports/markers)
urls=
[ ! -e reports/urls ] || urls=$(sort -u reports/urls)
lines() { printf '%s\n' "$1" | grep -c . || true; }
if [ "$exa" = real ] && [ "$(cat reports/urls 2>/dev/null | grep -c .)" != "$(lines "$markers")" ]; then
  echo "a search did not record its result URL: run down, up and search again" >&2; exit 2
fi
echo "searching for $(lines "$markers") markers, $(lines "$urls") result URLs, and the $# words given"
set -f # a URL may hold ? or *
set -- "$@" $markers $urls
set +f
mysql() { dc exec -T -e MYSQL_PWD=123456 mysql "$@"; }
# Each word of 12 characters or more is also searched as hex and as base64 at
# the three byte alignments (the middle of the encoding, which does not depend
# on the neighbours). Encoded in a container: BusyBox may have no base64.
# The hex form is encoded too: a PDF holds its title in hex, and a request holds
# the PDF in base64.
hex() { printf %s "$1" | od -An -tx1 | tr -d ' \n'; }
long=$(for w; do [ ${#w} -lt 12 ] || for w in "$w" "$(hex "$w")"; do printf '%s\nx%s\nxx%s\n' "$w" "$w" "$w"; done; done)
encoded=$(printf '%s\n' "$long" | mysql sh -c 'while IFS= read -r l; do printf %s "$l" | base64 -w0; echo; done')
[ "$(printf '%s\n' "$encoded" | grep -c '^[A-Za-z0-9+/=]\{16,\}$')" -eq "$(printf '%s\n' "$long" | wc -l)" ] || { echo "base64 failed" >&2; exit 1; }
n=$#
for w; do
  set -- "$@" -e "$w" # one -e per word: BusyBox takes a newline literally
  [ ${#w} -lt 12 ] || set -- "$@" -e "$(hex "$w")"
done
for b in $encoded; do set -- "$@" -e "$(printf %s "$b" | cut -c5-$((${#b} - 4)))"; done
shift $n
total=0
fail() { echo "  $1" >&2; total=$((total + 1)); }
# What a source holds may be a leak: only for this user, and only for now.
src=$(umask 077 && mktemp ./.scan.XXXXXX)
trap 'rm -f "$src"' EXIT
trap 'exit 1' HUP INT TERM # sh may skip the EXIT trap otherwise
end=scanend$$
# GNU grep, in the container: BusyBox's takes a minute for the same. No match (1)
# becomes success, so that any failure, also of exec, ends the scan.
count() { mysql sh -c 'LC_ALL=C grep -a -i -c -F "$@"; [ $? -le 1 ]' sh "$@" < "$src"; }
report() { # name, a word it must hold, patterns; the source is in $src
  name=$1 word=$2; shift 2
  # The last line must be found together with the hits: all of it was read.
  printf '\n%s\n' "$end" >> "$src"
  hits=$(($(count "$@" -e "$end") - 1)); control=$(count -e "$word")
  [ "$hits" -ge 0 ] || { fail "$name was not read to its end"; return; }
  printf '%-28s hits=%s control=%s\n' "$name" "$hits" "$control"
  total=$((total + hits))
  [ "$control" -gt 0 ] || fail "control not found: this source was not searched"
}

services="hardhat mysql tool-server file-parser broker"
[ "$exa" = real ] || services="$services mockexa"
[ -z "$(round)" ] || services="$services mysql-model broker-model mockupstream routershim gateway-main gateway-main-star gateway-off gateway-star gateway-search"
! alltools || services="$services gateway-new"
[ -z "$(dc --profile nginx ps -aq nginx-tool 2>/dev/null)" ] || services="$services nginx-tool"
for svc in $services; do
  id=$(dc --profile nginx ps -aq "$svc")
  [ -n "$id" ] || { fail "$svc has no container"; continue; }
  docker logs "$id" > "$src" 2>&1 || { fail "cannot read the log of $svc"; continue; }
  case $svc in
    hardhat) word="Starting Hardhat node" ;;
    mysql|mysql-model) word="ready for connections" ;;
    broker-model) word="Whitelist: enabled" ;;
    mockupstream) word="mockupstream listening" ;;
    routershim) word="routershim listening" ;;
    gateway-*) word="gateway listening" ;;
    tool-server) word='"tool run"' ;;
    broker) word="Whitelist: enabled" ;;
    file-parser) word="file-parser listening" ;;
    nginx-tool) word="ready for start up" ;;
    mockexa) # logs nothing at all, by design: there is nothing to search
      [ ! -s "$src" ] || fail "mockexa wrote a log"
      printf '%-28s not searched: empty by design (checked)\n' "log $svc"
      continue ;;
  esac
  report "log $svc" "$word" "$@"
done

if dc exec -T broker sh -c 'cat /app/logs/inference.log.*' > "$src"; then
  report "broker log files" "Whitelist: enabled" "$@"
else fail "cannot read the broker's log files"; fi

if [ -n "$(round)" ]; then
  if dc exec -T broker-model sh -c 'cat /app/logs/inference.log.*' > "$src"; then
    report "broker-model log files" "Whitelist: enabled" "$@"
  else fail "cannot read broker-model's log files"; fi
  # The gateways' metrics: their labels must hold nothing a caller sent. The
  # gateway image has no shell, so the broker's wget reads them.
  gateways="gateway-main gateway-main-star gateway-off gateway-star gateway-search"
  ! alltools || gateways="$gateways gateway-new"
  for g in $gateways; do
    if dc exec -T broker wget -qO- "http://$g:9090/metrics" > "$src"; then
      report "metrics of $g" "# HELP" "$@"
    else fail "cannot read the metrics of $g"; fi
  done
fi

# Files a container left: its own file system, and what file-parser has in
# memory, which an export does not include.
planted=scancontrol$$
for svc in tool-server file-parser broker; do
  if docker export "$(dc ps -aq "$svc")" > "$src"; then report "files of $svc" "root:x:0:0" "$@"
  else fail "cannot read the files of $svc"; fi
done
nothing_left || fail "a file was left, see above"
if dc exec -T file-parser sh -c "echo $planted > /tmp/$planted && find /tmp /run/file-parser && find /tmp -type f -exec cat {} + && rm /tmp/$planted" > "$src"; then
  report "file-parser's /tmp" "$planted" "$@"
else fail "cannot read file-parser's /tmp"; fi

mysql mysql -uroot -e "DROP DATABASE IF EXISTS scan_control; CREATE DATABASE scan_control; CREATE TABLE scan_control.t (v TEXT); INSERT INTO scan_control.t VALUES ('$planted')"
if mysql mysqldump -uroot --all-databases --skip-extended-insert > "$src"; then
  report "mysql dump" "$planted" "$@"
else fail "cannot dump MySQL"; fi
if mysql sh -c 'cd /var/lib/mysql && find . -type f -exec cat {} +' > "$src"; then
  report "mysql raw files" "$planted" "$@"
else fail "cannot read MySQL's files"; fi
mysql mysql -uroot -e 'DROP DATABASE scan_control'
if [ -n "$(round)" ]; then
  if dc exec -T -e MYSQL_PWD=123456 mysql-model sh -c 'mysqldump -uroot --all-databases --skip-extended-insert' > "$src"; then
    report "mysql-model dump" "CREATE TABLE" "$@"
  else fail "cannot dump mysql-model"; fi
fi

echo "total hits and failures: $total"
[ "$total" -eq 0 ]
