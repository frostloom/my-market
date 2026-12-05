#!/usr/bin/env python3
"""Creates the benchmark schema, its one table, and the seed rows.

Both runtimes read the same `bench_orders` schema; neither creates it, so a run
starts from a known, identical state instead of whatever a previous run left
behind. The runner calls this once before a group of runs, and again before each
run when `--reset` is passed.

Everything here is benchmark-only: the schema carries the contract's `bench_`
prefix and assert-owned.sh refuses any other name.
"""

import argparse
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
BENCH_ROOT = os.path.dirname(HERE)

DDL = [
    "CREATE DATABASE IF NOT EXISTS `bench_orders`",
    """CREATE TABLE IF NOT EXISTS `bench_orders`.bench_orders (
        order_no VARCHAR(32) PRIMARY KEY,
        tenant_id BIGINT UNSIGNED NOT NULL,
        status VARCHAR(16) NOT NULL,
        amount_cent BIGINT NOT NULL,
        created_at_ms BIGINT NOT NULL,
        KEY idx_tenant (tenant_id)
    )""",
    "DELETE FROM `bench_orders`.bench_orders",
    # One row the order_query scenario reads repeatedly. amount/status are fixed
    # so a wrong value in a reply is visible rather than plausible.
    "INSERT INTO `bench_orders`.bench_orders VALUES ('B0000001', 7001, 'created', 1234, 1767225600000)",
]


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--mysql-container", default="polyglot-bench-mysql-1")
    p.add_argument("--password", default=os.environ.get("BENCH_MYSQL_ROOT_PASSWORD"))
    args = p.parse_args(argv)

    if not args.password:
        print("seed: BENCH_MYSQL_ROOT_PASSWORD is required", file=sys.stderr)
        return 1

    script = ";\n".join(DDL) + ";"
    # The password goes through the container's environment, never argv.
    cmd = [
        "docker", "exec", "-i",
        "-e", "MYSQL_PWD",
        args.mysql_container,
        "mysql", "-uroot", "-e", script,
    ]
    env = dict(os.environ)
    env["MYSQL_PWD"] = args.password
    subprocess.check_call(cmd, env=env)
    print("seed: bench_orders ready")
    return 0


if __name__ == "__main__":
    sys.exit(main())
