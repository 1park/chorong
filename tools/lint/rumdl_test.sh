#!/bin/sh
set -eu

RUMDL_BIN="$1"
CONFIG_FILE="$2"
GO_MOD_SYMLINK="$3"

REPO_ROOT=$(cd "$(dirname "$(readlink "$GO_MOD_SYMLINK")")" && pwd)

exec "$RUMDL_BIN" check --no-cache --config "$CONFIG_FILE" "$REPO_ROOT"
