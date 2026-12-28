#!/bin/sh
# Install the manager binary (the agent is its `agent` subcommand) from the GitHub release assets.
#
# Usage:
#   curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
#   curl -sSL ... | sh -s -- v0.2.0
#
# Env: INSTALL_VERSION pins the version; INSTALL_DIR overrides the
# destination (default /usr/local/bin).
set -eu

REPO="Danil-Grigorev/cluster-api-provider-lima"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"

os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
x86_64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*)
	echo "install.sh: unsupported architecture: $arch" >&2
	exit 1
	;;
esac
case "$os" in
darwin | linux) ;;
*)
	echo "install.sh: unsupported OS: $os" >&2
	exit 1
	;;
esac

asset="manager-${os}-${arch}"
version="${1:-${INSTALL_VERSION:-}}"
if [ -n "$version" ]; then
	base="https://github.com/$REPO/releases/download/$version"
else
	base="https://github.com/$REPO/releases/latest/download"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

curl -fsSL -o "$tmp/$asset" "$base/$asset"

if curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" 2>/dev/null; then
	if command -v sha256sum >/dev/null 2>&1; then
		sum=sha256sum
	elif command -v shasum >/dev/null 2>&1; then
		sum="shasum -a 256"
	else
		sum=
	fi
	if [ -z "$sum" ]; then
		echo "install.sh: no sha256 tool found, skipping checksum verification"
	else
		expected=$(grep " $asset\$" "$tmp/checksums.txt" | cut -d' ' -f1)
		actual=$($sum "$tmp/$asset" | cut -d' ' -f1)
		if [ -z "$expected" ] || [ "$expected" != "$actual" ]; then
			echo "install.sh: checksum verification failed for $asset" >&2
			exit 1
		fi
		echo "install.sh: checksum ok"
	fi
fi

if install -m 0755 "$tmp/$asset" "$INSTALL_DIR/manager" 2>/dev/null; then
	:
else
	sudo install -m 0755 "$tmp/$asset" "$INSTALL_DIR/manager"
fi

echo "install.sh: installed $INSTALL_DIR/manager"
case ":$PATH:" in
*":$INSTALL_DIR:"*) ;;
*) echo "install.sh: note: $INSTALL_DIR is not in your PATH" ;;
esac
echo "Next: run 'manager agent install' to register autostart, or 'manager agent install --provider' to also scaffold the provider CR."
