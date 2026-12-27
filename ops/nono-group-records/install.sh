#!/bin/sh
# Run as root on the existing host, from a verified committed snapshot.
set -eu
test "$#" -eq 1
release=$1
case "$release" in /opt/nono-group-records/releases/*) ;; *) exit 2;; esac
base=/opt/nono-group-records
site=/etc/nginx/sites-available/qq.xiaofanqie.org
test -f "$release/service.py"
test -r /opt/qq-group-guard/private/onebot-token
install -d -m 700 "$base/data"
if [ ! -e "$base/config.json" ]; then
  install -m 600 "$release/config.example.json" "$base/config.json"
fi
/usr/bin/python3 -m unittest discover -s "$release" -v
prior=$(readlink -f "$base/current" 2>/dev/null || true)
backup="$base/nginx-before-$(date -u +%Y%m%dT%H%M%SZ).conf"
cp -p "$site" "$backup"
ln -sfn "$release" "$base/current.next"
mv -Tf "$base/current.next" "$base/current"
install -m 644 "$release/nono-group-records.service" /etc/systemd/system/nono-group-records.service
restore() {
  cp -p "$backup" "$site"
  if [ -n "$prior" ]; then
    ln -sfn "$prior" "$base/current.next"
    mv -Tf "$base/current.next" "$base/current"
    systemctl restart nono-group-records.service || true
  else
    systemctl disable --now nono-group-records.service || true
  fi
  nginx -t && systemctl reload nginx || true
}
trap 'restore' HUP INT TERM
if ! systemctl daemon-reload || ! systemctl enable --now nono-group-records.service; then
  restore; exit 1
fi
# Restart only our service on updates; never QQ, the webui, or the moderator.
if [ -n "$prior" ] && ! systemctl restart nono-group-records.service; then restore; exit 1; fi
ready=0
for n in 1 2 3 4 5 6 7 8 9 10; do
  if curl --noproxy '*' -fsS http://127.0.0.1:15100/health >/dev/null; then ready=1; break; fi
  sleep 1
done
if [ "$ready" != 1 ]; then
  journalctl -u nono-group-records.service -n 12 --no-pager
  restore; exit 1
fi
if ! /usr/bin/python3 - "$site" <<'PY'
import sys
from pathlib import Path
p=Path(sys.argv[1]);s=p.read_text()
marker='    include /opt/nono-group-records/current/nginx.locations.conf;'
anchor='    location / {\n        proxy_pass http://127.0.0.1:15099;'
if marker not in s:
    if s.count(anchor)!=1:raise SystemExit('unexpected nginx original location')
    s=s.replace(anchor,marker+'\n'+anchor)
filter_line="        sub_filter '</head>' '<script defer src=\"/group-records-assets/menu.js\"></script></head>';"
if filter_line not in s:
    s=s.replace(anchor,anchor+'\n        proxy_set_header Accept-Encoding "";\n'+filter_line+'\n        sub_filter_once on;')
p.write_text(s)
PY
then restore; exit 1; fi
if ! nginx -t || ! systemctl reload nginx; then restore; exit 1; fi
trap - HUP INT TERM
printf 'activated=%s\nnginx_backup=%s\n' "$release" "$backup"
systemctl is-active nono-group-records.service
curl --noproxy '*' -fsS http://127.0.0.1:15100/health
