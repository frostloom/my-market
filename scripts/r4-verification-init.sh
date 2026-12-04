#!/bin/bash
# Official mysql entrypoint sources *.sh; force UTF8 client on both DDL files.
# Mounted ONLY in the separate private verification project.
set -euo pipefail
MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4 < /r4-init/billing.sql
MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4 < /r4-init/market.sql
MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4 < /r4-init/owner.sql
