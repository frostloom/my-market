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
# After applying, it grants each module's account exactly the tables that
# module's migrations create. The migrations are the authority on table
# ownership, so a new table is granted on the next migrate run without anyone
# editing a grant list; and an account that is not granted a table cannot write
# it, which is what makes the cross-authority write ban fail closed.
#
# Environment (set by docker-compose):
#   MYSQL_HOST, MYSQL_PORT, MYSQL_USER, MYSQL_PASSWORD, MYSQL_DATABASE
#   MIGRATION_DIRS — colon-separated `name=directory` pairs.
#   READ_ONLY_GRANTS — colon-separated `account=table1,table2` pairs: tables
#     from another authority the account may read but not write. This list is
#     deliberately explicit: it is the code's cross-authority read set, and a
#     new read must be added here rather than inheriting a whole module.

set -eu

: "${MYSQL_HOST:=mysql}"
: "${MYSQL_PORT:=3306}"
: "${MYSQL_DATABASE:=commerce}"
: "${MIGRATION_DIRS:=core=/migrations/core:trade=/migrations/trade}"
: "${READ_ONLY_GRANTS:=commerce=merchant_order,checkout,after_sale_request}"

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

# ---- accounts and grants ----
#
# Each module's account gets CRUD on the tables its migrations create. The
# `commerce` (edge) account also gets SELECT on the trade tables it reads for
# conversation context validation. Anything not granted is refused by MySQL.
#
# The accounts are created here, not only in commerce-init.sql: the init file
# runs once on a fresh data volume, so a volume created before this file (or a
# stack whose mysql data predates it) has the database but no accounts. The
# passwords are the compose stack's development credentials; a real deployment
# injects its own, as `commerce-init.sql` says.

# The MySQL account a module's tables belong to.
#
# The module name in MIGRATION_DIRS is the schema_migration key (so a
# migration is applied once per module); the account name is who connects.
# They differ for core: its tables are written by the edge process, which
# connects as `commerce`.
account_for() {
    case "${1}" in
        core) echo commerce ;;
        *) echo "${1}" ;;
    esac
}

# Table names a module's migrations create, one per line.
tables_of() {
    cat "${1}"/*.sql 2>/dev/null \
        | sed -n 's/^[[:space:]]*CREATE TABLE[[:space:]][[:space:]]*\([A-Za-z0-9_]*\).*/\1/p' \
        | sort -u
}

grant_crud() {
    account=$1
    dir=$2
    for table in $(tables_of "${dir}"); do
        mysql ${mysql_args} -e "GRANT SELECT, INSERT, UPDATE, DELETE ON \`${MYSQL_DATABASE}\`.\`${table}\` TO '${account}'@'%'"
    done
}

grant_read() {
    account=$1
    table=$2
    mysql ${mysql_args} -e "GRANT SELECT ON \`${MYSQL_DATABASE}\`.\`${table}\` TO '${account}'@'%'"
}

for pair in $(echo "${MIGRATION_DIRS}" | tr ':' ' '); do
    module=${pair%%=*}
    dir=${pair#*=}
    [ -d "${dir}" ] || continue
    account=$(account_for "${module}")
    mysql ${mysql_args} -e "CREATE USER IF NOT EXISTS '${account}'@'%' IDENTIFIED BY '${account}'"
    grant_crud "${account}" "${dir}"
done

for pair in $(echo "${READ_ONLY_GRANTS}" | tr ':' ' '); do
    account=${pair%%=*}
    # The reader may not be a writer of any module (edge reads the trade facts
    # but writes only core tables through its own account), so create it here.
    mysql ${mysql_args} -e "CREATE USER IF NOT EXISTS '${account}'@'%' IDENTIFIED BY '${account}'"
    for table in $(echo "${pair#*=}" | tr ',' ' '); do
        grant_read "${account}" "${table}"
    done
done

mysql ${mysql_args} -e "FLUSH PRIVILEGES"

echo "commerce-migrate: ${applied} applied, ${skipped} already present"
