#!/usr/bin/env bash
# The contract check of the Go backend: the Python image and the Go image run on fresh data, get the same session of
# requests (scripts/contract_session.py says which and what is compared), then each goes on with the other's data folder.
#   scripts/contract-check.sh
# GO_IMAGE: an image of backend-go to use instead of building one; PYTHON_IMAGE: instead of the pinned Python image;
# KEEP: a folder to keep the logs and the report in.
#
# Nothing goes to another server: Brickognize, Rebrickable, Infomaniak and Claude are one stand-in container, and all
# three containers are in a network that leads nowhere, without published ports. Keys, tokens and photos are invented.
# Everything is in a temporary folder, removed at the end with the containers, the network and the image built here.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python_image="${PYTHON_IMAGE:-$(sed -nE 's/^python_image="(.*)"$/\1/p' "$root/scripts/compare-vision.sh")}"
name="brick-tidy-contract-$$"
tmp="$(mktemp -d)"
built=""
cleanup() {
    docker rm -f "$name-fake" "$name-python" "$name-go" >/dev/null 2>&1 || true
    docker network rm "$name" >/dev/null 2>&1 || true
    if [ -n "$built" ]; then docker rmi "$built" >/dev/null 2>&1 || true; fi
    if [ -n "${KEEP:-}" ]; then mkdir -p "$KEEP" && cp "$tmp"/*.log "$tmp"/state/*.jsonl "$KEEP" 2>/dev/null || true; fi
    rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

if [ -z "${GO_IMAGE:-}" ]; then
    built="$name-go:latest"
    docker build -q -t "$built" -f "$root/backend-go/Dockerfile" "$root" >/dev/null
fi
go_image="${GO_IMAGE:-$built}"

mkdir "$tmp"/{state,photos,certs}
in_python() {
    docker run --rm --network none --user "$(id -u):$(id -g)" -v "$tmp":/work -v "$root/scripts":/checks:ro \
        -e PYTHONDONTWRITEBYTECODE=1 "$python_image" "$@"
}
in_python python /checks/contract_session.py photos /work/photos &
photos=$!
# A certificate authority of this run alone, and one certificate for the names with a fixed https address
in_python sh -ec 'cd /work/certs
    openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=contract check" -keyout ca-key.pem -out ca.pem \
        -addext basicConstraints=critical,CA:true -addext keyUsage=critical,keyCertSign,cRLSign
    openssl req -newkey rsa:2048 -nodes -subj /CN=stand-in -keyout key.pem -out server.csr
    printf "%s\n" "subjectAltName=DNS:api.infomaniak.com,DNS:rebrickable.com,DNS:cdn.rebrickable.com" "extendedKeyUsage=serverAuth" \
        "keyUsage=critical,digitalSignature,keyEncipherment" "authorityKeyIdentifier=keyid" >ext
    openssl x509 -req -in server.csr -CA ca.pem -CAkey ca-key.pem -CAcreateserial -days 2 -extfile ext -out server.pem
' >"$tmp/certs.log" 2>&1
wait "$photos"

docker network create --internal "$name" >/dev/null
docker run -d --name "$name-fake" --network "$name" --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
    -v "$tmp":/work -v "$root/scripts":/checks:ro "$python_image" python /checks/contract_session.py fakes /work >/dev/null

status=0
python3 "$root/scripts/contract_session.py" session --name "$name" --work "$tmp" --root "$root" \
    --python-image "$python_image" --go-image "$go_image" 2>&1 | tee "$tmp/report.log" || status=$?
docker logs "$name-fake" >"$tmp/fake.log" 2>&1 || true
if [ "$status" != 0 ]; then echo "contract check failed" >&2; else echo "contract ok"; fi
exit "$status"
