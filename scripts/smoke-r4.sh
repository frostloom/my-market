#!/usr/bin/env bash
set -euo pipefail
ROOT=$(git rev-parse --show-toplevel)
[[ "$ROOT" == '/Users/bytedance/项目/my-market/.claude/worktrees/r4-seckill' ]] || { printf 'wrong verification worktree\n' >&2; exit 2; }
python3 -u "$ROOT/scripts/r4_smoke.py"
