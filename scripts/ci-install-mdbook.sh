#!/usr/bin/env bash

set -o errexit
set -o nounset
set -o pipefail

VERSION=${1}
OUTPUT_PATH=${2}

# Ensure the output folder exists
mkdir -p "${OUTPUT_PATH}"

# Install cargo
if ! command -v cargo >/dev/null 2>&1; then
  curl https://sh.rustup.rs -sSf | sh -s -- -y
fi
. "$HOME/.cargo/env"

# Install mdbook and preprocessors
cargo install mdbook --version "$VERSION" --root "$OUTPUT_PATH"
cargo install mdbook-fs-summary --version "=0.2.1" --root "$OUTPUT_PATH"
cargo install mdbook-toc --version "=0.14.2" --root "$OUTPUT_PATH"