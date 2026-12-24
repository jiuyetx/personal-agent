#!/bin/bash
# Disposable PostgreSQL, synthetic messages, no polling or sending to WeChat.
set -euo pipefail
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -f "$stage/check"; rmdir "$stage"' EXIT
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -ldflags="-s -w" -o "$stage/check" ./internal/wechat
COPYFILE_DISABLE=1 tar --no-xattrs -czf - migrations/001_sessions.sql migrations/002_memory.sql migrations/003_wechat.sql migrations/006_learning.sql migrations/007_learning_tool_audit.sql migrations/008_learning_analytics.sql migrations/009_learning_chatbi.sql migrations/010_learning_quiz.sql migrations/011_learning_dataops.sql testdata/w7-review.ndjson -C "$stage" check |
ssh -F "$HOME/.config/personal-agent/ssh.conf" osaka-db 'set -eu
stage=$(mktemp -d)
db=pa_learn_$(openssl rand -hex 8)
cleanup(){ sudo -u postgres dropdb --if-exists "$db"; rm -rf -- "$stage"; }
trap cleanup EXIT
cd "$stage"
tar xzf -
sudo -u postgres createdb "$db"
sed "s/ON DATABASE personal_agent /ON DATABASE $db /" migrations/001_sessions.sql | sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db"
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/003_wechat.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/002_memory.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/006_learning.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/007_learning_tool_audit.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/008_learning_analytics.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/009_learning_chatbi.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/010_learning_quiz.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/011_learning_dataops.sql
sudo chgrp personal-agent "$stage" check
chmod 750 "$stage" check
sudo -H -u personal-agent env PA_LEARNING_TEST_DB="$db" ./check -test.run "^TestLearningPostgres$" -test.v -test.timeout=2m
audit=$(sudo -u postgres psql -X -qtA -v ON_ERROR_STOP=1 -d "$db" <<"SQL"
SELECT count(*),
       count(*) FILTER (WHERE outcome = $$ok$$),
       count(*) FILTER (WHERE tool = $$learning_quizzes$$ AND outcome = $$ok$$ AND reason = $$empty$$),
       count(*) FILTER (WHERE outcome = $$invalid$$ AND reason = $$arguments$$),
       count(*) FILTER (WHERE outcome = $$denied$$ AND reason = $$unknown_tool$$),
       coalesce(sum(duplicates),0)
FROM agent.learning_tool_audit;
SQL
)
test "$audit" = "6|4|1|1|1|1"
printf "%s\n" "PostgreSQL audit verified: 6 calls, 1 redelivery."
sudo -H -u personal-agent env PA_LEARNING_TEST_DB="$db" ./check -test.run "^TestLearningAnalyticsPostgres$" -test.v -test.timeout=2m
sudo -H -u personal-agent env PA_LEARNING_TEST_DB="$db" ./check -test.run "^TestChatBIPostgres$" -test.v -test.timeout=2m
sudo -H -u personal-agent env PA_LEARNING_TEST_DB="$db" ./check -test.run "^TestQuizPostgres$" -test.v -test.timeout=2m
quiz_counts=$(sudo -u postgres psql -X -qtA -v ON_ERROR_STOP=1 -d "$db" <<"SQL"
SELECT (SELECT count(*) FROM agent.quiz_questions),
       (SELECT count(*) FROM agent.quiz_attempts),
       (SELECT count(*) FROM agent.quiz_reviews),
       (SELECT count(*) FROM agent.memories),
       (SELECT count(*) FROM agent.memory_jobs),
       (SELECT count(*) FROM agent.turns);
SQL
)
test "$quiz_counts" = "3|2|2|0|0|0"
printf "%s\n" "PostgreSQL verified: three questions, two answers, two reviews, zero memories, jobs, or chat turns."
chmod o+x testdata
chmod o+r testdata/w7-review.ndjson
sudo -H -u personal-agent env PA_LEARNING_TEST_DB="$db" PA_W7_INDEX="$stage/testdata/w7-review.ndjson" ./check -test.run "^(TestQuizReviewPostgres|TestCoachPostgres|TestDataOpsPostgres)$" -test.v -test.timeout=2m
'
