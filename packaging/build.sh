#!/bin/sh
# Run the VM Watcher checks and build the release artifacts.
set -eu
cd "$(dirname "$0")/.."
if ! command -v go >/dev/null 2>&1 && [ -x bin/sdk/go/bin/go ]; then
    export PATH="$(pwd)/bin/sdk/go/bin${PATH:+:$PATH}"
fi
exec go run -mod=readonly ./packaging/release "$@"
