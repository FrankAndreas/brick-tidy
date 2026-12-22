#!/usr/bin/env bash
# Every Python test has a Go test of the same name (test_foo_bar -> TestFooBar), or is listed in
# backend-go/parity-exceptions.txt. A listed test that has its Go test, or no longer exists, fails too, so the list
# only holds what is really missing.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
exceptions="$root/backend-go/parity-exceptions.txt"

python="$(cd "$root/backend/tests" && grep -HE '^[[:space:]]*(async )?def test_' test_*.py \
    | sed -E 's/^([^:]+):.*def (test_[A-Za-z0-9_]+).*/\1::\2/' | sort)"
go="$(grep -rhE '^func Test[A-Za-z0-9_]*\(' "$root/backend-go" --include='*_test.go' \
    | sed -E 's/^func (Test[A-Za-z0-9_]*)\(.*/\1/' | sort -u)"
listed="$(sed -E 's/#.*//; s/[[:space:]]+//g; /^$/d' "$exceptions" | sort)"
[ -n "$python" ] && [ -n "$go" ] || { echo "test-parity: found no tests" >&2; exit 1; }

failed=0
total=0
ported=0
while read -r test; do
    total=$((total + 1))
    name="Test$(sed -E 's/^test//; s/_+(.)/\U\1/g' <<<"${test#*::}")"
    if grep -qx "$name" <<<"$go"; then
        ported=$((ported + 1))
        if grep -qxF "$test" <<<"$listed"; then
            echo "ported, so take it off the exceptions: $test"
            failed=1
        fi
    elif ! grep -qxF "$test" <<<"$listed"; then
        echo "no Go test $name for $test"
        failed=1
    fi
done <<<"$python"
while read -r test; do
    if [ -n "$test" ] && ! grep -qxF "$test" <<<"$python"; then
        echo "no such Python test: $test"
        failed=1
    fi
done <<<"$listed"

echo "test-parity: $ported of $total Python tests have a Go test"
exit "$failed"
