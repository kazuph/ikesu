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
        # The footer distinguishes a complete stream from truncation even
        # when the last surviving package object is valid JSON.
        printf '{"@assure-complete":{}}\n' >>"$output/${target%/*}.json"
    done
}

lean_gate() {
    local snapshot="$temp/lean-snapshot" project input original copied after
    project="$snapshot/docs/formal/lean"
    original=$("$ledger" lean-source --root "$root")
    "$ledger" lean-inputs --root "$root" > "$temp/lean-inputs"
    while IFS= read -r input; do
        mkdir -p -- "$snapshot/${input%/*}"
        cp -- "$root/$input" "$snapshot/$input"
    done < "$temp/lean-inputs"
    mkdir -- "$project/.lake"
    chmod -R a-w "$snapshot"
    chmod u+w "$project/.lake"
    copied=$("$ledger" lean-source --root "$snapshot")
    if [[ $original != "$copied" || -w $project || -w $project/Audit.lean ]]; then
        echo 'Lean audit requires an unchanged, read-only source snapshot' >&2
        return 1
    fi
    echo 'Lean source restrictions passed (read-only snapshot)'
    printf 'source-sha256\t%s\n' "$copied" > "$temp/lean-audit.tsv"
    (
        cd -- "$project"
        unset LEAN_PATH LEAN_SRC_PATH
        toolchain=$(<lean-toolchain)
        version=$(lake env lean --version)
        if [[ $version != "Lean (version ${toolchain##*:v},"* ]]; then
            printf 'Unexpected Lean version: %s (wanted %s)\n' "$version" "$toolchain" >&2
            exit 1
        fi
        printf '%s\n' "$version"
        lake build
        lake build ikesu-layout-oracle
        lake env lean -DwarningAsError=true Audit.lean | tee -a "$temp/lean-audit.tsv"
    )
    after=$("$ledger" lean-source --root "$snapshot")
    if [[ $after != "$copied" || $original != "$("$ledger" lean-source --root "$root")" ]]; then
        echo 'Lean inputs changed during the audit' >&2
        return 1
    fi
    cd -- "$root"
}

check_lean_diff() {
    grep -Eq '"Action":"pass",.*"Test":"TestLeanLayoutDifferential"' "$1"
    grep -Fq 'Lean layout matched:' "$1"
}

premerge() (
    local pr=$1 repo identity base head merge links run old_attempt attempt initial completed temp i
    cd -- "$root"
    if [[ ! $pr =~ ^[1-9][0-9]*$ ]]; then
        echo 'usage: assure.sh premerge <PR number>' >&2
        return 2
    fi
    repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
    pr_identity() {
        gh api "repos/$repo/pulls/$pr" --jq 'select(.state == "open") | [.base.sha, .head.sha, .merge_commit_sha] | @tsv'
    }
    identity=$(pr_identity)
    read -r base head merge <<<"$identity"
    if [[ ! $base =~ ^[[:xdigit:]]{40}$ || ! $head =~ ^[[:xdigit:]]{40}$ || ! $merge =~ ^[[:xdigit:]]{40}$ ]]; then
        echo 'The open PR must have a current base, head and synthetic merge commit.' >&2
        return 1
    fi
    links=$(gh pr checks "$pr" --repo "$repo" --json name,link --jq '.[] | select(.name == "assure-delta") | .link')
    if [[ ! $links =~ /actions/runs/([0-9]+)/job/[0-9]+$ || $links == *$'\n'* ]]; then
        echo 'Expected one assure-delta check on this PR.' >&2
        return 1
    fi
    run=${BASH_REMATCH[1]}
    run_state() {
        gh api "repos/$repo/actions/runs/$run" |
            jq -r --arg head "$head" --arg base "$base" --argjson pr "$pr" --argjson run "$run" '
                select(.id == $run and .event == "pull_request_target" and .head_sha == $head and
                    (.path | split("@")[0]) == ".github/workflows/assure-delta.yml") |
                (.pull_requests // []) as $prs |
                select(($prs | length) == 0 or any($prs[]; .number == $pr and .base.sha == $base and .head.sha == $head)) |
                [.head_sha, .run_attempt, .status, .conclusion] | @tsv'
    }
    run_identity_matches() {
        local checked_attempt=$1 directory="$temp/$1"
        mkdir -p "$directory" &&
            gh run download "$run" --repo "$repo" --name "assure-run-identity-$checked_attempt" --dir "$directory" &&
            jq -e --arg repo "$repo" --argjson pr "$pr" --arg base "$base" --arg head "$head" \
                --arg merge "$merge" --argjson run "$run" --argjson attempt "$checked_attempt" \
                '. == {repo: $repo, pr: $pr, base: $base, head: $head, merge: $merge, run: $run, attempt: $attempt}' \
                "$directory/assure-run-identity.json" >/dev/null
    }
    initial=$(run_state)
    local run_head status conclusion
    read -r run_head old_attempt status conclusion <<<"$initial"
    # A pull_request_target run reports the PR head as head_sha; the identity
    # artifact below binds it to this PR's base and merge tree.
    if [[ $run_head != "$head" || ! $old_attempt =~ ^[0-9]+$ || $status != completed ]]; then
        echo 'Expected a finished assure-delta run for this PR, base and head. If the base or merge tree changed, wait for a new PR run.' >&2
        return 1
    fi
    temp=$(mktemp -d "${TMPDIR:-/tmp}/ikesu-premerge.XXXXXX")
    trap 'rm -rf -- "$temp"' EXIT
    # GitHub can omit pull_requests on a run. Validate the event identity
    # published by that exact run attempt in both cases.
    if ! run_identity_matches "$old_attempt"; then
        echo 'The existing run does not cover the current PR merge tree. Wait for a new PR run.' >&2
        return 1
    fi
    gh run rerun "$run" --repo "$repo"
    # Wait for GitHub to expose a newer attempt before watching. A completed
    # result from the previous attempt cannot authorize this merge.
    attempt=$old_attempt
    for ((i=0; i<30; i++)); do
        completed=$(run_state)
        read -r run_head attempt status conclusion <<<"$completed"
        [[ $run_head == "$head" && $attempt =~ ^[0-9]+$ ]] || return 1
        (( attempt > old_attempt )) && break
        sleep 1
    done
    if (( attempt <= old_attempt )); then
        echo 'GitHub did not expose a new assure-delta attempt.' >&2
        return 1
    fi
    gh run watch "$run" --repo "$repo" --exit-status
    completed=$(run_state)
    read -r run_head attempt status conclusion <<<"$completed"
    if [[ $run_head != "$head" || ! $attempt =~ ^[0-9]+$ || $status != completed || $conclusion != success ]] ||
        (( attempt <= old_attempt )); then
        echo 'The new assure-delta attempt did not succeed.' >&2
        return 1
    fi
    if ! run_identity_matches "$attempt" || [[ $(pr_identity) != "$identity" ]]; then
        echo 'The reviewed base, head or merge tree changed. Wait for a new PR run.' >&2
        return 1
    fi
    printf 'assure-delta passed: PR #%s head=%s merge=%s run=%s attempt=%s\n' "$pr" "$head" "$merge" "$run" "$attempt"
    # The audit judges declarations; the other checks judge results (Lean
    # proofs, tests, TLA+, lint). Every check on this head must be green.
    failing=$(gh pr checks "$pr" --repo "$repo" --json name,bucket \
        --jq '[.[] | select(.bucket != "pass" and .bucket != "skipping") | .name] | join(", ")')
    if [[ -n $failing ]]; then
        echo "Checks not green on this head: $failing" >&2
        return 1
    fi
    # Merge only the audited head, so a push after the audit cannot slip in.
    gh pr merge "$pr" --repo "$repo" --merge --match-head-commit "$head"
)

if [[ ${1:-} == premerge ]]; then
    [[ $# == 2 ]] || { echo 'usage: assure.sh premerge <PR number>' >&2; exit 2; }
    premerge "$2"
    exit
fi

if [[ ${1:-} == vet ]]; then
    [[ $# == 4 ]] || { echo 'usage: assure.sh vet <trusted-vet> <source-root> <output-dir>' >&2; exit 2; }
    vet_targets "$2" "$3" "$4"
    exit
fi

mode=${1:-check}
if [[ $# -gt 1 || ( $mode != check && $mode != generate && $mode != lean ) ]]; then
    echo 'usage: assure.sh [check|generate|lean]' >&2
    exit 2
fi
temp=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/ikesu-assure.XXXXXX")
cleanup() {
    if [[ -d "$temp/lean-snapshot" ]]; then
        chmod -R u+w "$temp/lean-snapshot"
    fi
    rm -rf -- "$temp"
}
trap cleanup EXIT
ledger="$temp/ikesu-ledger"

cd -- "$root/tools/assure"
go build -o "$ledger" ./cmd/ikesu-ledger
lean_gate
export IKESU_LEAN_REQUIRED=1
export IKESU_LEAN_ORACLE="$temp/lean-snapshot/docs/formal/lean/.lake/build/bin/ikesu-layout-oracle"
if [[ $mode == lean ]]; then
    go test -json -tags ikesu_contracts -count=1 -run '^TestLeanLayout' ./internal/layout |
        tee "$temp/lean-diff.jsonl"
    check_lean_diff "$temp/lean-diff.jsonl"
    exit
fi
cd -- "$root/tools/assure"
go test -json ./... | tee "$temp/tools-tests.json"
go build -o "$temp/ikesu-vet" ./cmd/ikesu-vet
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
check_lean_diff "$temp/spec-tests.json"
if [[ $mode == generate ]]; then
    "$ledger" generate "${vet_args[@]}" --lean-audit "$temp/lean-audit.tsv"
fi
"$ledger" check "${vet_args[@]}" --lean-audit "$temp/lean-audit.tsv" --proof-receipt "$temp/proof.jsonl" --test-json "$temp/spec-tests.json"
# The coverage ledger accepts a lean evidence only if Audit.lean printed it.
"$ledger" coverage --root "$root" --lean-audit "$temp/lean-audit.tsv"
go test -json -race -count=1 ./internal/assure/...
go test -json -tags ikesu_contracts -count=1 ./internal/assure/...
