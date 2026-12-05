#!/usr/bin/env bash
set -euo pipefail

file="nix/package.nix"
attr=".#default.goModules"
fake="sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

current="$(sed -n 's/^ *vendorHash = "\(sha256-[^"]*\)";$/\1/p' "$file")"
if [[ -z "$current" ]]; then
    echo "${file} has no vendorHash = \"sha256-...\"; line" >&2
    exit 1
fi

set_hash() {
    sed -i "s#vendorHash = \"$1\";#vendorHash = \"$2\";#" "$file"
}

if nix build "$attr" --no-link 2>/dev/null; then
    echo "${file}: vendorHash = ${current} (current)"
    exit 0
fi

set_hash "$current" "$fake"
log="$(nix build "$attr" --no-link 2>&1 || true)"
got="$(sed -n 's/^ *got: *\(sha256-[^ ]*\)$/\1/p' <<< "$log" | head -n 1)"
if [[ -z "$got" ]]; then
    set_hash "$fake" "$current"
    echo "nix build ${attr} fails for a reason other than a stale vendorHash:" >&2
    tail -n 20 <<< "$log" >&2
    exit 1
fi
set_hash "$fake" "$got"

nix build "$attr" --no-link
echo "${file}: vendorHash = ${got} (was ${current})"
