#!/bin/sh
# Apply the Java commerce migrations to the compose MySQL, in order, once each.
#
# Why a script and not Flyway: the migrations are Flyway-shaped resources
# (`db/migration/V<n>__*.sql`) but no Java module wires the Flyway runtime yet
# (see the ledger rulings for Tasks 1–11). Shipping a "migration" container that
# only prints a message would leave the compose stack with an empty schema and
# call it migrated. This applier is the smallest honest thing: it applies the
# same files Flyway would, in version order, and records each one so a second run
# is a no-op.
#
# It is deliberately NOT a Flyway replacement: no checksums, no repair, no
# out-of-order support. When Flyway is wired into the Java services, delete this
# file and the `commerce-migrate` service together.
#
# The version key is `<module>:<Vn>`, not `<Vn>`: commerce-core and trade-service
# both start at V1 and share one database, so a version-only key would let core's
# V1 hide trade's V1. Modules have no foreign keys across them, so module order
# is free; within a module, `sort -V` keeps V2 before V10.
#
# Environment (set by docker-compose):
#   MYSQL_HOST, MYSQL_PORT, MYSQL_USER, MYSQL_PASSWORD, MYSQL_DATABASE
#   MIGRATION_DIRS — colon-separated `name=directory` pairs.

set -eu

: "${MYSQL_HOST:=mysql}"
: "${MYSQL_PORT:=3306}"
: "${MYSQL_DATABASE:=commerce}"
: "${MIGRATION_DIRS:=core=/migrations/core:trade=/migrations/trade}"

mysql_args="-h${MYSQL_HOST} -P${MYSQL_PORT} -u${MYSQL_USER} --skip-column-names --batch"
if [ -n "${MYSQL_PASSWORD:-}" ]; then
    # Never on argv: the MySQL client would otherwise expose it in `ps`.
    export MYSQL_PWD="${MYSQL_PASSWORD}"
fi

# Wait for the server itself, not only the container healthcheck: it can pass a
# moment before this connection is accepted.
i=0
until mysql ${mysql_args} -e 'SELECT 1' >/dev/null 2>&1; do
    i=$((i + 1))
    if [ "${i}" -gt 60 ]; then
        echo "commerce-migrate: ${MYSQL_HOST}:${MYSQL_PORT} did not accept a connection" >&2
        exit 1
    fi
    sleep 2
done

mysql ${mysql_args} -e "CREATE DATABASE IF NOT EXISTS \`${MYSQL_DATABASE}\`
    CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
mysql ${mysql_args} -e "CREATE TABLE IF NOT EXISTS \`${MYSQL_DATABASE}\`.schema_migration (
    module     VARCHAR(64)  NOT NULL,
    version    VARCHAR(64)  NOT NULL,
    applied_at TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (module, version)
) ENGINE=InnoDB"

applied=0
skipped=0

for pair in $(echo "${MIGRATION_DIRS}" | tr ':' ' '); do
    module=${pair%%=*}
    dir=${pair#*=}
    [ -d "${dir}" ] || continue
    # `sort -V` orders V1 < V2 < V10; a lexical sort would apply V10 before V2.
    for f in $(ls "${dir}"/*.sql 2>/dev/null | sort -V); do
        base=$(basename "${f}")
        version=${base%%__*}
        done_before=$(mysql ${mysql_args} -e \
            "SELECT COUNT(*) FROM \`${MYSQL_DATABASE}\`.schema_migration
             WHERE module='${module}' AND version='${version}'")
        if [ "${done_before}" != "0" ]; then
            skipped=$((skipped + 1))
            continue
        fi
        echo "commerce-migrate: applying ${module}/${base}"
        mysql ${mysql_args} "${MYSQL_DATABASE}" < "${f}"
        mysql ${mysql_args} -e \
            "INSERT INTO \`${MYSQL_DATABASE}\`.schema_migration (module, version)
             VALUES ('${module}', '${version}')"
        applied=$((applied + 1))
    done
done

echo "commerce-migrate: ${applied} applied, ${skipped} already present"
