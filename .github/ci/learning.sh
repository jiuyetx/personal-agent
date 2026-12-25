#!/usr/bin/env bash
# Fresh cluster on an ephemeral runner. Never read an operator's HOME.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
stage=$(mktemp -d)
cleanup() {
  if [[ -f "$stage/db/postmaster.pid" ]]; then
    pg_ctl -D "$stage/db" -m fast -w stop >/dev/null || return
  fi
  rm -rf -- "$stage"
}
trap cleanup EXIT
go test -race -c -o "$stage/check" ./internal/wechat
export HOME="$stage" PGHOST="$stage" PGUSER=postgres PGPORT=5432
mkdir -p "$HOME/.config/personal-agent"
umask 077
initdb -D "$stage/db" -U postgres -E UTF8 --locale=C --auth-local=trust --auth-host=scram-sha-256 >/dev/null
# Refuse to continue if the dedicated runner's loopback port isn't available.
pg_ctl -D "$stage/db" -l "$stage/postgres.log" -o "-k $stage -h 127.0.0.1 -p 5432" -w start
password=$(openssl rand -hex 24)
psql -Xq -v ON_ERROR_STOP=1 <<<"CREATE ROLE personal_agent LOGIN PASSWORD '$password'"
printf '{"local":true,"user":"personal_agent","password":"%s"}\n' "$password" > "$HOME/.config/personal-agent/postgres.json"
export PA_W7_INDEX="$PWD/testdata/w7-review.ndjson"
for suite in regression w12 w13; do
  PA_LEARNING_TEST_DB=pa_learn_$(openssl rand -hex 8)
  export PA_LEARNING_TEST_DB
  createdb "$PA_LEARNING_TEST_DB"
  for sql in migrations/{001,003,005,002,006,007,008,009,010,011,012,013,014}_*.sql; do
    sed "s/ON DATABASE personal_agent /ON DATABASE $PA_LEARNING_TEST_DB /" "$sql" |
      psql -Xq -v ON_ERROR_STOP=1 -d "$PA_LEARNING_TEST_DB"
  done
  if [[ "$suite" == regression ]]; then
    "$stage/check" -test.list '^Test.*Postgres$' > "$stage/expected"
    test -s "$stage/expected"
    "$stage/check" -test.run '^Test.*Postgres$' -test.v -test.timeout=4m | tee "$stage/results"
    while read -r name; do grep -q "^--- PASS: $name " "$stage/results"; done < "$stage/expected"
  else
    PA_W12_SCENARIOS="$PWD/testdata/$suite-scenarios.json" "$stage/check" -test.run '^TestW12Observe$' -test.v -test.timeout=4m > "$stage/output"
    sed -n 's/^W12_OBSERVATION //p' "$stage/output" | jq -s . > "$stage/rows"
    python3 evaluation/w12.py --suite "$suite" --observations "$stage/rows" --regression
  fi
done
