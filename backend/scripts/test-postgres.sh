#!/bin/sh
set -e

# run the go tests in a container, against the dev postgres service or sqlite
# uses docker only, no host go toolchain is needed
#
# postgres needs the dev service running, from the orchestrator root:
#   docker compose up -d postgres
#
# usage, arguments after the mode go to go test (default ./...):
#   ./backend/scripts/test-postgres.sh ./repository/... -run TestX
#   ./backend/scripts/test-postgres.sh --sqlite ./repository/...
#
# every test database on postgres is created and dropped by the tests through
# the admin DSN below, override it with PC_TEST_PG_DSN. /tmp is a tmpfs, the
# sqlite tests are slow on a slow disk mount.

# pinned image, the go.mod toolchain (golang:1.27.3)
GO_IMAGE="golang@sha256:2920bb124f1a2e12a1d39f0cab756ae0068441ee1da7655dec7f5e374944095b"
NETWORK=${NETWORK:-orchestrator_default}
PC_TEST_PG_DSN=${PC_TEST_PG_DSN:-postgres://postgres:TEST@postgres:5432/postgres?sslmode=disable}
CACHE_VOLUME="phishingclub-test-gocache"
# pinned image for psql, the same as the dev postgres service
PG_IMAGE="postgres:17.12@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9"

# resolve the backend dir from this script location so it works from any cwd
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
BACKEND_DIR=$(cd "$SCRIPT_DIR/.." && pwd)

USER_ID=$(id -u)
GROUP_ID=$(id -g)

PC_TEST_DB=postgres
if [ "$1" = "--sqlite" ]; then
	PC_TEST_DB=""
	shift
fi
if [ $# -eq 0 ]; then
	set -- ./...
fi

# a test binary killed by a timeout or a panic skips its cleanups and leaves
# its pctest_ databases behind, drop those first. a database still in use by
# another run has connections and is not dropped (no FORCE), the error is
# ignored. names are checked against the exact pattern testdb makes.
if [ "$PC_TEST_DB" = "postgres" ]; then
	docker run --rm -i --network "$NETWORK" -e PGDSN="$PC_TEST_PG_DSN" "$PG_IMAGE" sh -s <<'EOF'
psql "$PGDSN" -Atq -c "SELECT datname FROM pg_database WHERE datname ~ '^pctest_[0-9a-f]{16}$'" |
while read -r name; do
	if printf '%s\n' "$name" | grep -Eqx 'pctest_[0-9a-f]{16}'; then
		psql "$PGDSN" -q -c "DROP DATABASE IF EXISTS $name" 2>/dev/null || true
	fi
done
# template databases, see testdb.OpenMigrated. the test process that made
# one holds an advisory lock keyed by the tag in its name while it lives, a
# template is dropped only when that lock is free, its process is gone.
psql "$PGDSN" -Atq -c "SELECT datname FROM pg_database WHERE datname ~ '^pctpl_[0-9a-f]{16}_[0-9]{1,6}$'" |
while read -r name; do
	if printf '%s\n' "$name" | grep -Eqx 'pctpl_[0-9a-f]{16}_[0-9]{1,6}'; then
		tag=$(printf '%s\n' "$name" | cut -d_ -f2)
		psql "$PGDSN" -q 2>/dev/null <<SQL || true
SELECT pg_try_advisory_lock(('x' || '$tag')::bit(64)::bigint) AS free \gset
\if :free
DROP DATABASE IF EXISTS $name;
\endif
SQL
	fi
done
EOF
fi

# PC_TEST_SQL_LOG set to a host directory writes the SQL every test database
# runs there, see testdb.EnvSQLLog
SQL_LOG_ARGS=""
if [ -n "$PC_TEST_SQL_LOG" ]; then
	SQL_LOG_ARGS="-v $PC_TEST_SQL_LOG:/sqllog -e PC_TEST_SQL_LOG=/sqllog"
fi

# PC_PERF=1 runs the timed tests that are skipped by default, such as
# TestPortalReadPerformance
PERF_ARGS=""
if [ "$PC_PERF" = "1" ]; then
	PERF_ARGS="-e PC_PERF=1"
fi

# the build cache volume is created owned by root, hand it to the user once
docker volume create "$CACHE_VOLUME" >/dev/null
docker run --rm -v "$CACHE_VOLUME":/gocache "$GO_IMAGE" chown "$USER_ID:$GROUP_ID" /gocache

docker run --rm \
	--network "$NETWORK" \
	--tmpfs /tmp:exec,size=8g,uid="$USER_ID" \
	-u "$USER_ID:$GROUP_ID" \
	-e HOME=/tmp \
	-e GOCACHE=/gocache \
	-e GOFLAGS=-mod=vendor \
	-e GOTOOLCHAIN=local \
	-e PC_TEST_DB="$PC_TEST_DB" \
	-e PC_TEST_PG_DSN="$PC_TEST_PG_DSN" \
	$SQL_LOG_ARGS \
	$PERF_ARGS \
	-v "$CACHE_VOLUME":/gocache \
	-v "$BACKEND_DIR":/src \
	-w /src \
	"$GO_IMAGE" \
	go test -tags dev "$@"
