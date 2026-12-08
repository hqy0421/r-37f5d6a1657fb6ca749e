#!/bin/sh
# Reproduces the dual-recorder single-segment alignment described in the
# task: two independent archives (different clocks and segment numbers), one
# chosen segment each, aligned at the same elapsed time from speech start.
set -eu

trial=$(mktemp -d)
pid=
cleanup() {
	if [ -n "$pid" ]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf -- "$trial"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

export PATH="${PATH}:/opt/go/bin"
port=${LANGUAGERELAY_CROSS_PORT:-18091}
base="http://127.0.0.1:$port"

go build -o "$trial/languagerelay" ./cmd/languagerelay
"$trial/languagerelay" -addr "127.0.0.1:$port" -data "$trial/shows" >"$trial/log" 2>&1 &
pid=$!
tries=0
until curl -fsS "$base/healthz" >/dev/null 2>&1; do
	tries=$((tries + 1))
	if ! kill -0 "$pid" 2>/dev/null || [ "$tries" -ge 30 ]; then
		cat "$trial/log" >&2
		exit 1
	fi
	sleep 1
done

curl -fsS -H 'Content-Type: application/json' --data-binary @fixtures/recorder-a.json "$base/shows" >/dev/null
curl -fsS -H 'Content-Type: application/json' --data-binary @fixtures/recorder-b.json "$base/shows" >/dev/null

cat >"$trial/req800.json" <<'JSON'
{
  "title": "开场段德语双档对照",
  "elapsed_ms": 800,
  "a": {"show_id": "harbor-rec-a", "segment_id": "a-open"},
  "b": {"show_id": "harbor-rec-b", "segment_id": "b-seg-01"}
}
JSON
curl -fsS -H 'Content-Type: application/json' --data-binary @"$trial/req800.json" "$base/cross-checks" >"$trial/material800.json"

# Both cutoffs are derived on each archive's own clock: A 1000+800=1800, B 5200+800=6000.
grep -q '"segment_start_ms":1000,"elapsed_ms":800,"cutoff_ms":1800' "$trial/material800.json"
grep -q '"segment_start_ms":5200,"elapsed_ms":800,"cutoff_ms":6000' "$trial/material800.json"
# At T=800 recorder A has the valid German chain completing exactly at the cutoff.
grep -q '"id":"a-open-de","segment_id":"a-open","target":"de","budget_ms":1000},"status":"covered","selected_id":"a-de-main","elapsed_ms":800' "$trial/material800.json"
# Recorder B has no German output yet; the in-progress hop stays in the relay roster.
grep -q '"id":"b-d-de","segment_id":"b-seg-01","target":"de","budget_ms":1000},"status":"missing","candidates":\[\]' "$trial/material800.json"
grep -q '"id":"b-de-live","segment_id":"b-seg-01","parent_id":"b-en-pivot"' "$trial/material800.json"

mid=$(sed -n 's/^{"id":"\(cc-[0-9a-f]\{24\}\)".*/\1/p' "$trial/material800.json")
[ -n "$mid" ]

curl -fsS "$base/cross-checks/$mid/evidence.csv" >"$trial/material.csv"
grep -q 'a-open-de,de,1000,covered,a-de-main,800,1800' "$trial/material.csv"
grep -q 'b-d-de,de,1000,missing' "$trial/material.csv"
grep -q '5200,800,6000' "$trial/material.csv"
grep -q 'b-de-live(heard+550/voiced+950)' "$trial/material.csv"

curl -fsS -X POST "$base/cross-checks/$mid/verify" >"$trial/verify.json"
grep -q '"ok":true' "$trial/verify.json"

# A later aligned moment (T=950) lets B's German complete; it creates a new
# sheet and must not alter the frozen T=800 comparison.
cat >"$trial/req950.json" <<'JSON'
{
  "title": "开场段德语对照-乙档补齐后",
  "elapsed_ms": 950,
  "a": {"show_id": "harbor-rec-a", "segment_id": "a-open"},
  "b": {"show_id": "harbor-rec-b", "segment_id": "b-seg-01"}
}
JSON
curl -fsS -H 'Content-Type: application/json' --data-binary @"$trial/req950.json" "$base/cross-checks" >"$trial/material950.json"
grep -q '"status":"covered","selected_id":"b-de-live","elapsed_ms":950' "$trial/material950.json"
curl -fsS "$base/cross-checks/$mid" >"$trial/readback.json"
grep -q '"id":"b-d-de","segment_id":"b-seg-01","target":"de","budget_ms":1000},"status":"missing","candidates":\[\]' "$trial/readback.json"

cat "$trial/material800.json"
echo
cat "$trial/material.csv"
echo "Cross-check demo PASS: aligned T=800 (A covered at cutoff 1800, B missing at cutoff 6000 with relay recorded), CSV read-back, recompute and frozen-history guarantees."
