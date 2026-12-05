#!/usr/bin/env bash
# Compile and consistency checks for a Nexus-Hub checkout. Never runs go test.
# Prints "ok <step>", "fail <step>" or "skip <step>" per step; exit 1 on any fail.
set -u
cd "$(dirname "${BASH_SOURCE[0]}")/.." || exit 1

failed=0
out=$(mktemp) || exit 1
trap 'rm -f "$out"' EXIT

report() { # step rc
	if [ "$2" -eq 0 ]; then
		echo "ok $1"
	else
		echo "fail $1"
		tail -n 20 "$out" | sed 's/^/  /'
		failed=1
	fi
}

run() { # step cmd...
	local step=$1
	shift
	"$@" >"$out" 2>&1
	report "$step" $?
}

step_gofmt() {
	local list
	list=$(gofmt -l cmd internal 2>&1)
	local rc=$?
	printf '%s\n' "$list" >"$out"
	if [ "$rc" -ne 0 ] || [ -n "$list" ]; then
		return 1
	fi
	return 0
}

step_generate() {
	local before after
	before=$(command git status --porcelain 2>&1)
	make generate >"$out" 2>&1 || return 1
	after=$(command git status --porcelain 2>&1)
	if [ "$before" != "$after" ]; then
		echo "make generate changed files:" >"$out"
		diff <(printf '%s\n' "$before") <(printf '%s\n' "$after") >>"$out"
		return 1
	fi
	return 0
}

run build go build ./...
run vet go vet ./...
step_gofmt
report gofmt $?
run docs make docs-check

if command -v goose >/dev/null 2>&1; then
	run migrations goose -dir db/migrations validate
else
	echo "skip migrations"
fi

if command -v sqlc >/dev/null 2>&1; then
	step_generate
	report generate $?
else
	echo "skip generate"
fi

exit "$failed"
