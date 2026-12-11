#!/usr/bin/env bash
# Copies family-hub-theme (the family apps' look) from a family-hub release into frontend/theme/.
# Usage: scripts/update-theme.sh 1.1.1   (from any folder; needs curl and tar)
set -euo pipefail

version="${1:?usage: scripts/update-theme.sh <version>, e.g. 1.1.1}"
url="https://github.com/FrankAndreas/family-hub/releases/download/theme-v${version}/family-hub-theme-${version}.tgz"
target="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/frontend/theme"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

curl -fsSL "$url" -o "$tmp/theme.tgz"
tar -xzf "$tmp/theme.tgz" -C "$tmp"
src="$tmp/package"
[ -f "$src/theme.css" ] || { echo "no package/theme.css in $url" >&2; exit 1; }

rm -rf "$target"
mkdir -p "$target/fonts"
cp "$src/theme.css" "$src/theme-init.js" "$target/"
cp "$src/fonts/nunito-latin.woff2" "$src/fonts/OFL.txt" "$target/fonts/"
echo "$version" > "$target/VERSION"
echo "family-hub-theme $version in $target"
