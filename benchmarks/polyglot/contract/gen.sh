#!/usr/bin/env bash
# Regenerate the Go contract code into benchmarks/polyglot/gen.
#
# Run from this directory. Generating from the repository root picks up the
# root buf.gen.yaml instead and writes the benchmark proto into
# services/mall-gen/, which is product code — this script exists so that cannot
# happen by accident.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
PATH="$(go env GOPATH)/bin:$PATH" exec buf generate
