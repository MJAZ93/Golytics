#!/bin/sh
# Golytics — instalar ou actualizar directamente no servidor, a partir da pasta da aplicação:
#
#   cd /opt/a-minha-app && curl -fsSL https://raw.githubusercontent.com/MJAZ93/Golytics/main/install.sh | sh
#
# Descarrega o binário da última release do GitHub e abre o assistente, que escolhe sozinho o
# serviço que corre nesta pasta. Argumentos passam para o setup: … | sh -s -- --update
# Repositório privado: GITHUB_TOKEN=… (um token com leitura do repositório) ou o gh com login.
set -eu
REPO=MJAZ93/Golytics

case "$(uname -s)" in Linux) ;; *) echo "✗ o Golytics corre em Linux; no Mac use: golytics install SERVIDOR"; exit 1 ;; esac
case "$(uname -m)" in
  x86_64 | amd64) ARCH=amd64 ;;
  aarch64 | arm64) ARCH=arm64 ;;
  *) echo "✗ arquitectura $(uname -m) não suportada"; exit 1 ;;
esac
ASSET=golytics-linux-$ARCH
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
BIN=$TMP/golytics

echo "→ a descarregar $ASSET ($REPO, última release)"
if curl -fsSL -o "$BIN" "https://github.com/$REPO/releases/latest/download/$ASSET" 2>/dev/null; then
  :
elif command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
  gh release download -R "$REPO" -p "$ASSET" -O "$BIN"
elif [ -n "${GITHUB_TOKEN:-}" ]; then
  API=https://api.github.com/repos/$REPO
  # the asset's API url comes just before its name in the release JSON
  URL=$(curl -fsSL -H "Authorization: Bearer $GITHUB_TOKEN" "$API/releases/latest" |
    tr ',' '\n' | awk -v n="\"$ASSET\"" '/"url": *"[^"]*\/releases\/assets\//{u=$0} $0 ~ "\"name\": *" n {print u; exit}' |
    sed 's/.*"\(https[^"]*\)".*/\1/')
  [ -n "$URL" ] || { echo "✗ não encontrei $ASSET na última release"; exit 1; }
  curl -fsSL -H "Authorization: Bearer $GITHUB_TOKEN" -H "Accept: application/octet-stream" -o "$BIN" "$URL"
else
  echo "✗ não consegui descarregar. O repositório é privado: corra com GITHUB_TOKEN=… ou faça gh auth login."
  exit 1
fi
chmod 755 "$BIN"
"$BIN" version >/dev/null || { echo "✗ o binário descarregado não corre"; exit 1; }
echo "✓ Golytics $("$BIN" version)"

SUDO=""
[ "$(id -u)" = 0 ] || SUDO=sudo
# stdin is this script when piped from curl: the wizard reads the terminal
if (: </dev/tty) 2>/dev/null; then
  $SUDO "$BIN" setup --dir "$PWD" "$@" </dev/tty
else
  $SUDO "$BIN" setup --dir "$PWD" "$@"
fi
