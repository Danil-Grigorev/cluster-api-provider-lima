#!/usr/bin/env bash

set -o errexit
set -o nounset
set -o pipefail

VERSION=${1}
OUTPUT_PATH=${2}

# Ensure the output folder exists
mkdir -p "${OUTPUT_PATH}"

# Install cargo pinned to a toolchain the mdbook preprocessors build with
RUST_TOOLCHAIN=1.98.0

if ! command -v cargo >/dev/null 2>&1; then
  curl https://sh.rustup.rs -sSf | sh -s -- -y --default-toolchain "$RUST_TOOLCHAIN"
fi
. "$HOME/.cargo/env"

CARGO=(cargo)
if command -v rustup >/dev/null 2>&1; then
  rustup toolchain install "$RUST_TOOLCHAIN"
  CARGO=(cargo "+$RUST_TOOLCHAIN")
fi

# Install mdbook and preprocessors
"${CARGO[@]}" install mdbook --version "$VERSION" --root "$OUTPUT_PATH"
"${CARGO[@]}" install mdbook-fs-summary --version "=0.2.1" --root "$OUTPUT_PATH"
"${CARGO[@]}" install mdbook-toc --version "=0.14.2" --root "$OUTPUT_PATH"
"${CARGO[@]}" install mdbook-mermaid --version "=0.16.2" --root "$OUTPUT_PATH"