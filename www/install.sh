#!/usr/bin/env bash
#
# Install openroutines:
#   curl -fsSL https://get.openroutines.dev/install.sh | bash
#
# OPENROUTINES_VERSION=vX.Y.Z pins a version (default: the latest release).
# OPENROUTINES_INSTALL_DIR=/path overrides the install location (~/.local/bin).
set -euo pipefail

BASE_URL="https://get.openroutines.dev"

fail() {
  printf '%s\n' "$@" >&2
  exit 1
}

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
  darwin | linux) ;;
  *) fail "Unsupported OS: $OS" ;;
esac

ARCH=$(uname -m)
case "$ARCH" in
  x86_64 | amd64) ARCH="amd64" ;;
  aarch64 | arm64) ARCH="arm64" ;;
  *) fail "Unsupported architecture: $ARCH" ;;
esac

VERSION="${OPENROUTINES_VERSION:-}"
if [ -z "$VERSION" ]; then
  VERSION=$(curl -fsSL "$BASE_URL/version.txt") || fail "Could not fetch $BASE_URL/version.txt."
fi

# A quoted ~ in OPENROUTINES_INSTALL_DIR reaches us unexpanded; expand it.
INSTALL_DIR="${OPENROUTINES_INSTALL_DIR:-$HOME/.local/bin}"
INSTALL_DIR="${INSTALL_DIR/#\~/$HOME}"

RELEASE_URL="https://github.com/steadyspacecorp/openroutines/releases/download/$VERSION"

TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT
cd "$TMP_DIR"

echo "Downloading openroutines $VERSION ($OS/$ARCH)..."
curl -fsSLO "$RELEASE_URL/checksums.txt" || fail "Could not download $RELEASE_URL/checksums.txt."

# Two programs, released together and installed side by side: openroutines,
# and openroutines-harness, the model process it starts for each run.
# Releases before the harness existed publish only the first, and agents
# pinned to one of them still install through this script.
mkdir -p "$INSTALL_DIR"
for NAME in openroutines openroutines-harness; do
  BINARY="${NAME}_${VERSION}_${OS}_${ARCH}"
  if [ "$NAME" = openroutines-harness ] && ! awk -v f="$BINARY" '$2 == f { found = 1 } END { exit !found }' checksums.txt; then
    continue
  fi
  curl -fsSLO "$RELEASE_URL/$BINARY" || fail "Could not download $RELEASE_URL/$BINARY."

  EXPECTED=$(awk -v f="$BINARY" '$2 == f { print $1; exit }' checksums.txt)
  [ -n "$EXPECTED" ] || fail "No checksum for $BINARY in checksums.txt."
  ACTUAL=$( (sha256sum "$BINARY" 2>/dev/null || shasum -a 256 "$BINARY") | awk '{ print $1 }')
  [ "$EXPECTED" = "$ACTUAL" ] || fail "Checksum mismatch for $BINARY!" "  Expected: $EXPECTED" "  Actual:   $ACTUAL"

  chmod +x "$BINARY"
  # Stage beside the target and rename into place: atomic, and safe while the
  # program is running -- cp over a live binary fails with ETXTBSY on Linux
  # and can corrupt the running process on macOS.
  cp "$BINARY" "$INSTALL_DIR/.$NAME.new"
  mv -f "$INSTALL_DIR/.$NAME.new" "$INSTALL_DIR/$NAME"
done

echo "Installed openroutines $VERSION to $INSTALL_DIR"
case ":$PATH:" in
  *":$INSTALL_DIR:"*) ;;
  *) echo "Note: $INSTALL_DIR is not on your PATH." ;;
esac
