#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
mkdir -p reports
rm -f reports/coverage.out

coverage_dir=$(mktemp -d)
trap 'rm -rf "$coverage_dir"' EXIT
BOOKING_E2E_COVERDIR="$coverage_dir" go -C apps/api test -count=1 ./e2e

# go test can succeed with the real E2E skipped if Docker is unavailable.
set -- "$coverage_dir"/covcounters.*
if [ ! -f "$1" ]; then
    echo "El E2E con PostgreSQL no produjo cobertura del binario." >&2
    exit 1
fi

go -C apps/api tool covdata textfmt -i "$coverage_dir" -o "$coverage_dir/coverage.out"
sed 's|^bookingms/|apps/api/|' "$coverage_dir/coverage.out" > reports/coverage.out
