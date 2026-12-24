#!/bin/sh
# Grant each module's MySQL account exactly the tables that module's migrations
# create.
#
# Why this is not part of Flyway: Flyway migrates, it does not manage MySQL
# accounts. The grants are what makes the cross-authority write ban a fact
# rather than a convention — an account that is not granted a table cannot write
# it. The migration files are the authority on table ownership, so a new table is
# granted on the next run without anyone editing a list here; a table nobody's
# migrations create is granted to nobody.
#
# It runs after `commerce-migrate` (Flyway), against the schema Flyway produced.
# It does not apply migrations and does not record versions: that is Flyway's
# history table now.
#
# Environment (set by docker-compose):
#   MYSQL_HOST, MYSQL_PORT, MYSQL_USER, MYSQL_PASSWORD, MYSQL_DATABASE
#   MIGRATION_DIRS — colon-separated `module=directory` pairs.
#   READ_ONLY_GRANTS — colon-separated `account=table1,table2` pairs: tables
#     from another authority the account may read but not write. This list is
#     deliberately explicit: it is the code's cross-authority read set, and a
#     new read must be added here rather than inheriting a whole module.
#   WRITE_GRANTS — colon-separated `account=table1,table2` pairs: tables
#     another module's migrations create that the account must write for its
#     transactional analytics outbox or relay (INSERT/SELECT/UPDATE).

set -eu

: "${MYSQL_HOST:=mysql}"
: "${MYSQL_PORT:=3306}"
: "${MYSQL_DATABASE:=commerce}"
: "${MIGRATION_DIRS:=core=/migrations/core:trade=/migrations/trade}"
: "${READ_ONLY_GRANTS:=commerce=merchant_order,checkout,after_sale_request:trade=product,product_sku,sku_price,shop,shop_membership,ai_workspace_membership,customer_address}"
: "${WRITE_GRANTS:=trade=analytics_outbox}"

mysql_args="-h${MYSQL_HOST} -P${MYSQL_PORT} -u${MYSQL_USER} --skip-column-names --batch"
if [ -n "${MYSQL_PASSWORD:-}" ]; then
    # Never on argv: the MySQL client would otherwise expose it in `ps`.
    export MYSQL_PWD="${MYSQL_PASSWORD}"
fi

i=0
until mysql ${mysql_args} -e 'SELECT 1' >/dev/null 2>&1; do
    i=$((i + 1))
    if [ "${i}" -gt 60 ]; then
        echo "commerce-grant: ${MYSQL_HOST}:${MYSQL_PORT} did not accept a connection" >&2
        exit 1
    fi
    sleep 2
done

# The MySQL account a module's tables belong to.
#
# The module name in MIGRATION_DIRS is the migration directory's name; the
# account name is who connects. They differ for core: its tables are written by
# the edge process, which connects as `commerce`.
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

# Identifiers are backtick-quoted so a table named like a keyword still works.
#
# The escaping is `\`` (one backslash, one backtick): inside double quotes that
# is a literal backtick. Writing `\\`` would be a backslash followed by an
# unescaped backtick, which starts a command substitution — the shell would run
# `commerce` and `order_line` as commands, grant nothing, and still exit 0.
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

grant_write() {
    account=$1
    table=$2
    mysql ${mysql_args} -e "GRANT SELECT, INSERT, UPDATE ON \`${MYSQL_DATABASE}\`.\`${table}\` TO '${account}'@'%'"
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

for pair in $(echo "${WRITE_GRANTS}" | tr ':' ' '); do
    account=${pair%%=*}
    mysql ${mysql_args} -e "CREATE USER IF NOT EXISTS '${account}'@'%' IDENTIFIED BY '${account}'"
    for table in $(echo "${pair#*=}" | tr ',' ' '); do
        grant_write "${account}" "${table}"
    done
done

mysql ${mysql_args} -e "FLUSH PRIVILEGES"

echo "commerce-grant: grants applied"
