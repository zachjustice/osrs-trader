#!/usr/bin/env bash
# Runs on the production host after a load run, and only reads. It prints the
# host evidence the harness's report leaves out: journal write-lock holds,
# server log lines the report doesn't parse, deploys, kernel OOM kills and
# sar's CPU, paging, memory and I/O records for the run's window.
#
# Usage: ssh flipprod 'bash -s -- "<since>" "<until>"' < evidence.sh
#
# since and until are the host's local time (UTC), "YYYY-MM-DD HH:MM:SS".
# Quote them inside the remote string: ssh joins its arguments at spaces. A
# window may cross one midnight, not more.
set -uo pipefail

usage='usage: evidence.sh "YYYY-MM-DD HH:MM:SS" "YYYY-MM-DD HH:MM:SS"'
since=${1:?$usage} until=${2:?$usage}
stamp='^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$'
for t in "$since" "$until"; do
  [[ $t =~ $stamp ]] || { echo "evidence.sh: '$t' is not YYYY-MM-DD HH:MM:SS" >&2; exit 2; }
done
sa_dir=${FLIP_EVIDENCE_SA_DIR:-/var/log/sysstat}
window=(--since "$since" --until "$until" --no-pager)

# The report already reads slow requests, scorer passes and database-busy
# lines; publications and installs are routine.
known='flip web: slow request |market pass |write lock held|published generation|installed generation|database is locked|SQLITE_BUSY'

for unit in flip-web flip-scorer; do
  lines=$(journalctl -u "$unit" -o short-iso "${window[@]}")
  echo "## $unit: other log lines by shape"
  # Drop journald's prefix and log's timestamp, then numbers, so lines that
  # differ only in values count together.
  shapes=$(grep -vE "$known" <<<"$lines" | sed -E 's/^[^ ]+ [^ ]+ [^:]+: //; s#^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9:]{8} ##; s/[0-9]+(\.[0-9]+)?/N/g' |
    grep -v '^$' | cut -c1-160 | sort | uniq -c | sort -rn | head -25)
  echo "${shapes:-none}"
  [[ $unit == flip-web ]] && web=$lines
done

echo "## journal write lock held over 1s"
# Go durations, e.g. 850ms, 1.2s or 1m2.5s, in seconds.
grep 'write lock held' <<<"$web" |
  sed -E 's/^([^ ]+) .*write lock held ([^ ]+) by ([^ ]+) \(statements ([^,]+), commit ([^,]+), (committed|rolled back); waited ([^ ]+) to acquire.*/\1|\3|\2|\4|\5|\6|\7/' |
  awk -F'|' '
    function secs(d,   t, n) {
      t = 0
      while (match(d, /^[0-9.]+/)) {
        n = substr(d, 1, RLENGTH) + 0; d = substr(d, RLENGTH + 1)
        if (d ~ /^ms/) { t += n / 1000; d = substr(d, 3) }
        else if (d ~ /^s/) { t += n; d = substr(d, 2) }
        else if (d ~ /^m/) { t += n * 60; d = substr(d, 2) }
        else if (d ~ /^h/) { t += n * 3600; d = substr(d, 2) }
        else break
      }
      return t
    }
    function max(k, v, a) { if (!(k in a) || v > a[k]) a[k] = v }
    NF == 7 {
      k = $2; h = secs($3); n[k]++; total++; sum[k] += h
      if ($6 == "rolled back") rb[k]++
      max(k, h, mh); max(k, secs($4), ms); max(k, secs($5), mc); max(k, secs($7), mw)
      minute[substr($1, 12, 5)]++
    }
    END {
      printf "count %d\n", total
      for (k in n)
        printf "%s: %d (%d rolled back), mean %.2fs, max held %.2fs, statements %.2fs, commit %.2fs, waited %.2fs\n",
          k, n[k], rb[k], sum[k] / n[k], mh[k], ms[k], mc[k], mw[k]
      if (total) {
        line = "per minute:"
        for (m in minute) line = line " " m "=" minute[m]
        print line
      }
    }'

echo "## deploys"
deploys=$(journalctl -u 'flip-deploy-*' -o short-iso "${window[@]}" | grep 'deploy: ')
echo "${deploys:-none}"

echo "## kernel OOM kills"
ooms=$(journalctl -k -o short-iso "${window[@]}" | grep -iE 'out of memory|killed process')
echo "${ooms:-none}"

# sar keeps one file per day of the month.
day() { echo "$sa_dir/sa${1:8:2}"; }
if [[ ${since:0:10} == "${until:0:10}" ]]; then
  spans=("$(day "$since") ${since:11} ${until:11}")
else
  spans=("$(day "$since") ${since:11} 23:59:59" "$(day "$until") 00:00:00 ${until:11}")
fi
for flag in -u -W -r -b; do
  echo "## sar $flag"
  for span in "${spans[@]}"; do
    read -r file start end <<<"$span"
    # The first two lines are the host banner and a blank.
    sar "$flag" -f "$file" -s "$start" -e "$end" 2>&1 | tail -n +3
  done
done
