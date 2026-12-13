#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
export GOWORK=off GOFLAGS=-mod=readonly GOTOOLCHAIN=local

vet_targets() {
    local vet_tool=$1 source=$2 output=$3 target diagnostics
    cd -- "$source"
    for target in linux/amd64 darwin/arm64; do
        printf 'assure vet %s\n' "$target"
        diagnostics="$output/${target%/*}.stderr"
        # unitchecker writes diagnostics to stdout and returns success with
        # -json. The ledger interprets diagnostic arrays and analysis errors.
        if ! GOOS="${target%/*}" GOARCH="${target#*/}" CGO_ENABLED=0 \
            go vet -vettool="$vet_tool" -json ./... >"$output/${target%/*}.json" 2>"$diagnostics"; then
            cat "$diagnostics" >&2
            return 1
        fi
        # The first run may download pinned modules even with -mod=readonly.
        if [[ -s $diagnostics ]]; then
            cat "$diagnostics" >&2
            if grep -Eqv '^go: downloading [^[:space:]]+ v[^[:space:]]+$' "$diagnostics"; then
                return 1
            fi
        fi
    done
}

if [[ ${1:-} == vet ]]; then
    [[ $# == 4 ]] || { echo 'usage: assure.sh vet <trusted-vet> <source-root> <output-dir>' >&2; exit 2; }
    vet_targets "$2" "$3" "$4"
    exit
fi

mode=${1:-check}
if [[ $# -gt 1 || ( $mode != check && $mode != generate ) ]]; then
    echo 'usage: assure.sh [check|generate]' >&2
    exit 2
fi
temp=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/ikesu-assure.XXXXXX")
trap 'rm -rf -- "$temp"' EXIT
ledger="$temp/ikesu-ledger"

cd -- "$root/tools/assure"
go test -json ./... | tee "$temp/tools-tests.json"
go build -o "$temp/ikesu-vet" ./cmd/ikesu-vet
go build -o "$ledger" ./cmd/ikesu-ledger
vet_targets "$temp/ikesu-vet" "$root" "$temp"

vet_args=(--vet-json "linux/amd64=$temp/linux.json" --vet-json "darwin/arm64=$temp/darwin.json")
"$ledger" spec-packages >"$temp/spec-packages"
: >"$temp/proof.jsonl"
: >"$temp/spec-tests.json"
module=$(go list -m)
while IFS= read -r directory; do
    ASSURE_PROOF_RECEIPT="$temp/proof.jsonl" ASSURE_PROOF_PACKAGE="$module/${directory#./}" \
        go test -json -tags ikesu_contracts -count=1 "$directory" | tee -a "$temp/spec-tests.json"
done <"$temp/spec-packages"
if [[ $mode == generate ]]; then
    "$ledger" generate "${vet_args[@]}"
fi
"$ledger" check "${vet_args[@]}" --proof-receipt "$temp/proof.jsonl" --test-json "$temp/spec-tests.json"
go test -json -race -count=1 ./internal/assure/...
go test -json -tags ikesu_contracts -count=1 ./internal/assure/...
