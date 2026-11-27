#!/usr/bin/env bash
# Installs (or updates) AlwaysDevOPS for one project on a server, over SSH.
#
#   deploy/install.sh SERVER CONFIG.json [--to a@x.com,b@y.com] [--smtp-from /path/on/server/app.env] [--start]
#
#   SERVER       SSH host (e.g. testlake)
#   CONFIG.json  the project config; the instance is named after the file (mavonela.json → alwaysdevops@mavonela)
#   --to         recipients (stored in /etc/alwaysdevops/<name>.env as ALWAYSDEVOPS_TO, not in the config)
#   --smtp-from  copy the SMTP_* lines from this env file on the server (only the first time)
#   --start      enable and (re)start the service; without it the script installs and runs `check` only
#
# Re-running updates the binary and the config and keeps the state and the env file.
set -euo pipefail

SERVER=${1:?server}
CONFIG=${2:?config.json}
shift 2
TO="" SMTP_FROM="" START=0
while [ $# -gt 0 ]; do
  case "$1" in
    --to) TO=$2; shift 2 ;;
    --smtp-from) SMTP_FROM=$2; shift 2 ;;
    --start) START=1; shift ;;
    *) echo "unknown option $1"; exit 2 ;;
  esac
done
NAME=$(basename "$CONFIG" .json)
HERE=$(cd "$(dirname "$0")/.." && pwd)
VERSION=$(git -C "$HERE" describe --tags --always --dirty 2>/dev/null || echo dev)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

echo "→ building $VERSION"
(cd "$HERE" && go test ./... >/dev/null && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=$VERSION" -o "$TMP/alwaysdevops" ./cmd/alwaysdevops)
cp "$CONFIG" "$TMP/$NAME.json"
cp "$HERE/deploy/alwaysdevops@.service" "$TMP/"

echo "→ shipping to $SERVER"
ssh "$SERVER" "rm -rf /tmp/alwaysdevops.new && mkdir -p /tmp/alwaysdevops.new"
COPYFILE_DISABLE=1 tar czf - --no-xattrs -C "$TMP" . | ssh "$SERVER" "tar xzf - -C /tmp/alwaysdevops.new"

ssh "$SERVER" "NAME='$NAME' TO='$TO' SMTP_FROM='$SMTP_FROM' START='$START' bash -s" <<'REMOTE'
set -euo pipefail
N=/tmp/alwaysdevops.new
id alwaysdevops >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin alwaysdevops
usermod -a -G systemd-journal,adm alwaysdevops
install -m 755 $N/alwaysdevops /usr/local/bin/alwaysdevops
install -d -m 750 -o root -g alwaysdevops /etc/alwaysdevops
install -m 640 -o root -g alwaysdevops $N/$NAME.json /etc/alwaysdevops/$NAME.json
install -m 644 $N/alwaysdevops@.service /etc/systemd/system/alwaysdevops@.service
ENV=/etc/alwaysdevops/$NAME.env
if [ ! -f $ENV ]; then
  install -m 640 -o root -g alwaysdevops /dev/null $ENV
  echo "# AlwaysDevOPS ($NAME): SMTP_HOST SMTP_PORT SMTP_USER SMTP_PASS SMTP_FROM ALWAYSDEVOPS_TO" >> $ENV
  if [ -n "$SMTP_FROM" ] && [ -f "$SMTP_FROM" ]; then
    grep -E '^SMTP_(HOST|PORT|USER|PASS|FROM)=' "$SMTP_FROM" >> $ENV || true
    echo "  SMTP copied from $SMTP_FROM"
  fi
fi
if [ -n "$TO" ]; then
  sed -i '/^ALWAYSDEVOPS_TO=/d' $ENV
  echo "ALWAYSDEVOPS_TO=$TO" >> $ENV
fi
rm -rf $N
systemctl daemon-reload
echo "→ check (as the service user)"
sudo -u alwaysdevops bash -c "set -a; . $ENV; set +a; /usr/local/bin/alwaysdevops check -config /etc/alwaysdevops/$NAME.json" || true
if [ "$START" = 1 ]; then
  systemctl enable alwaysdevops@$NAME >/dev/null 2>&1
  systemctl restart alwaysdevops@$NAME
  sleep 3
  systemctl is-active alwaysdevops@$NAME
  journalctl -u alwaysdevops@$NAME -n 10 --no-pager -o cat
else
  echo "installed, not started. To start:  systemctl enable --now alwaysdevops@$NAME"
fi
REMOTE
