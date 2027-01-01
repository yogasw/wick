#!/usr/bin/env bash
# Common plugin SDK and dependency inputs, excluding the generated catalog.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
git ls-tree HEAD -- pkg/plugin pkg/connector pkg/entity plugins/tags plugins/go.mod plugins/go.sum go.mod go.sum go.work go.work.sum | sha256sum | cut -d' ' -f1
