#!/bin/sh
# Runs the unit tests with the race detector and fails when the total statement
# coverage is below COVERAGE_MIN percent (SPEC.md section 9).
set -eu

: "${COVERAGE_MIN:?set COVERAGE_MIN, for example COVERAGE_MIN=80}"

profile="$(mktemp)"
trap 'rm -f "$profile"' EXIT

go test -race -coverprofile="$profile" ./...

total="$(go tool cover -func="$profile" | awk '/^total:/ { sub("%", "", $NF); print $NF }')"
[ -n "$total" ] || { echo "FAIL coverage: no total in the profile"; exit 1; }

if ! awk -v total="$total" -v min="$COVERAGE_MIN" 'BEGIN { exit !(total + 0 >= min + 0) }'; then
	echo "FAIL coverage: $total% of statements, minimum $COVERAGE_MIN%"
	exit 1
fi
echo "PASS coverage: $total% of statements, minimum $COVERAGE_MIN%"
