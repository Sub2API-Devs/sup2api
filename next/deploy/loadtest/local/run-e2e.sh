#!/bin/bash
# One end-to-end run (README §2) with the collection of §3 and the checks of
# §4: sets the PG latency, runs k6, samples pending rows and lock waits every
# second, waits until the billing has drained, then reconciles.
#
#   PGURL=postgres://...direct...  BASE_URL=http://127.0.0.1:8090  API_KEY=sk-...  USER_ID=2  MODEL=... \
#     bash run-e2e.sh <label> <one-way ms> <k6 STEPS> <STEP_DURATION>
#
# PGURL must reach PostgreSQL directly (not through toxiproxy), so the
# sampler measures the core and not itself. Results go to ${OUT:-./out}/<label>.
set -u
LBL=$1 LAT=$2 STEPS=$3 SD=$4
: "${PGURL:?}" "${BASE_URL:?}" "${API_KEY:?}" "${USER_ID:?}" "${MODEL:?}"
HERE=$(cd "$(dirname "$0")" && pwd)
O=${OUT:-./out}/$LBL; mkdir -p "$O"; rm -f "$O/stop"
q() { psql "$PGURL" -qAt "$@"; }
sh "$HERE/lat.sh" "$LAT" > "$O/toxics.txt"
START=$(q -c "select now()"); echo "$START" > "$O/start.txt"
SCOPE="user_id=$USER_ID and created_at>='$START'"
USCOPE="u.user_id=$USER_ID and u.created_at>='$START'"
q -c "select balance from user_balances where user_id=$USER_ID" > "$O/balance_before.txt"
q -c "select pg_stat_statements_reset()" >/dev/null 2>&1
( while [ ! -f "$O/stop" ]; do
    q -F, -c "select to_char(now(),'HH24:MI:SS'),
      (select count(*) from usage_logs where $SCOPE and billing_status in ('pending','failed')),
      (select count(*) from usage_logs where $SCOPE),
      (select count(*) from pg_stat_activity where wait_event_type='Lock')" >> "$O/samples.csv"
    sleep 1
  done ) &
SP=$!
k6 run -e BASE_URL="$BASE_URL" -e API_KEY="$API_KEY" -e MODEL="$MODEL" -e SCENARIO=step -e STEPS="$STEPS" -e STEP_DURATION="$SD" \
  --summary-export "$O/k6-summary.json" "$HERE/../k6/billing.js" > "$O/k6.txt" 2>&1
# Drain: no pending row and the row count unchanged for 5 s in a row.
T0=$(date +%s); last=-1; stable=0
while [ $stable -lt 5 ]; do
  r=$(q -c "select count(*) filter (where billing_status in ('pending','failed')), count(*) from usage_logs where $SCOPE")
  if [ "${r%%|*}" = 0 ] && [ "${r##*|}" = "$last" ]; then stable=$((stable+1)); else stable=0; fi
  last=${r##*|}; sleep 1
done
echo "drain_seconds=$(( $(date +%s) - T0 - 5 ))" > "$O/drain.txt"
touch "$O/stop"; wait $SP
q -c "select billing_status, status_code, count(*), sum(total_cost) from usage_logs where $SCOPE group by 1, 2 order by 1, 2" > "$O/usage_by_status.txt"
q -c "select balance from user_balances where user_id=$USER_ID" > "$O/balance_after.txt"
# billed cost | usage: ledger total | billed rows with a cost | their ledger rows | duplicated keys
q -F' ' -c "select
  (select sum(total_cost) from usage_logs where $SCOPE and billing_status='billed'),
  (select -sum(l.delta) from balance_ledger l join usage_logs u on l.idempotency_key='usage:'||u.request_id where $USCOPE),
  (select count(*) from usage_logs where $SCOPE and billing_status='billed' and total_cost>0),
  (select count(*) from balance_ledger l join usage_logs u on l.idempotency_key='usage:'||u.request_id where $USCOPE),
  (select count(*) from (select idempotency_key from balance_ledger where user_id=$USER_ID group by 1 having count(*)>1) d)" > "$O/recon.txt"
# Bill lag from the end of the request (created_at is its start) to the ledger row: p50, p99, max ms.
q -c "select round(percentile_cont(0.5) within group (order by x)::numeric, 1), round(percentile_cont(0.99) within group (order by x)::numeric, 1), round(max(x)::numeric, 1)
  from (select extract(epoch from l.created_at - u.created_at) * 1000 - u.latency_ms x
        from usage_logs u join balance_ledger l on l.idempotency_key = 'usage:' || u.request_id where $USCOPE) s" > "$O/bill_ms.txt"
q -c "select calls, round(mean_exec_time::numeric, 3), left(regexp_replace(query, '\s+', ' ', 'g'), 60) from pg_stat_statements order by calls desc limit 10" > "$O/pgss.txt" 2>&1
psql "$PGURL" -v lo="$USER_ID" -v hi="$USER_ID" -f "$HERE/../pgbench/verify.sql" > "$O/verify.txt" 2>&1
sh "$HERE/lat.sh" 0
echo "done $LBL: $(cat "$O/drain.txt"); recon: $(cat "$O/recon.txt")"
