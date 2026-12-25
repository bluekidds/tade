#!/bin/sh
# The one way to check this repository, the same locally and in CI.
#   sh ci.sh rules [base-ref]   repository rules (ci/), against the merge base with base-ref
#   sh ci.sh fast  [base-ref]   rules, gofmt, vet and a macOS arm64 cross build
#   sh ci.sh test  [tags]       the whole test suite; with tadenet, what that variant adds to it
#   sh ci.sh test-full          both variants completely (main and releases)
#   sh ci.sh mac                compile the Mac app (on a Mac; does not touch a running Tade)
#   sh ci.sh all   [base-ref]   what a pull request runs: fast, test, test tadenet, mac
# base-ref defaults to origin/main, then main.
# The tests run in parallel processes (ci/test.go); TADE_TEST_PROCS sets how many.
# Used by the workflow: sh ci.sh changes [base-ref], sh ci.sh test-changed <scope>, sh ci.sh gate
set -eu
cd "$(dirname "$0")"
GOTOOLCHAIN=go1.24.7
GOFLAGS=
export GOTOOLCHAIN GOFLAGS

usage() { echo "usage: sh ci.sh rules|fast|test|test-full|mac|all [base-ref|tags]" >&2; exit 2; }
step() { echo "== $*"; }

rules() { step "rules"; go run ./ci rules ${1:+"$1"}; }

fast() {
  rules "${1:-}"
  step "gofmt"
  root=$(go env GOROOT)
  out=$("$root/bin/gofmt" -l .)
  if [ -n "$out" ]; then echo "not gofmt-ed (run gofmt -w on them):"; echo "$out"; exit 1; fi
  for tags in "" tadenet; do
    step "vet (tags \"$tags\")"
    go vet -tags "$tags" ./...
    step "build darwin/arm64 (tags \"$tags\")"
    CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -tags "$tags" -o /dev/null .
  done
}

tests() {
  case "${1:-}" in
    "") mode=full ;;
    tadenet) mode=tadenet ;;
    *) usage ;;
  esac
  run_tests "$mode"
}

run_tests() { step "test ($1)"; go run ./ci test "$1"; }

test_full() {
  run_tests full
  run_tests tadenet-full
}

# test_changed runs what the scope from `changes` needs. Only a pull request gets the short tadenet
# run; anything else, or not knowing, gets the complete one.
test_changed() {
  case "${1:-}" in
    docs) run_tests docs ;;
    mac) run_tests mac ;;
    all)
      if [ "${EVENT:-}" = pull_request ]; then tests ""; tests tadenet; else test_full; fi ;;
    *) echo "not known what changed: '${1:-}'" >&2; exit 1 ;;
  esac
}

mac() {
  step "Mac app"
  (cd mac && swift build -c release)
}

# gate is the one status to require on a pull request. It reads the results of the other jobs from
# the environment and fails unless everything that had to run has passed.
gate() {
  fail() { echo "gate: FAIL: $*"; exit 1; }
  case "${EVENT:-}" in pull_request|push|workflow_dispatch) ;; *) fail "unknown event '${EVENT:-}'" ;; esac
  [ "${RULES:-}" = success ] || fail "rules: ${RULES:-no result}"
  if [ "$EVENT" = pull_request ]; then
    case "${DRAFT:-}" in
      true) fail "draft: full tests not run. Mark the pull request ready for review to run them." ;;
      false) ;;
      *) fail "draft state unknown" ;;
    esac
  fi
  case "${SCOPE:-}:${MAC_NEEDED:-}" in
    docs:false | mac:true | all:true | all:false) ;;
    *) fail "what changed is not known or contradicts itself: scope '${SCOPE:-}', Mac build needed '${MAC_NEEDED:-}'" ;;
  esac
  [ "${LINUX:-}" = success ] || fail "linux tests: ${LINUX:-no result}"
  case "${MAC_NEEDED:-}" in
    true) [ "${MAC:-}" = success ] || fail "Mac app build: ${MAC:-no result}" ;;
    false) case "${MAC:-}" in success|skipped) ;; *) fail "Mac app build: ${MAC:-no result}" ;; esac ;;
    *) fail "not known whether the Mac app had to be built" ;;
  esac
  echo "gate: ok"
}

cmd=${1:-}
[ $# -le 2 ] || usage
case "$cmd" in
  rules) rules "${2:-}" ;;
  fast) fast "${2:-}" ;;
  test) tests "${2:-}" ;;
  test-full) test_full ;;
  test-changed) test_changed "${2:-}" ;;
  mac) mac ;;
  all)
    fast "${2:-}"
    tests ""
    tests tadenet
    if [ "$(uname -s)" = Darwin ]; then mac; else echo "== Mac app: NOT BUILT (not a Mac)"; fi ;;
  changes) go run ./ci changes ${2:+"$2"} ;;
  gate) gate ;;
  *) usage ;;
esac
