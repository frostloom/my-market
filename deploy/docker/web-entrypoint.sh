#!/bin/sh
# 前端容器的入口：把部署配置写成 /config.js、渲染 nginx 配置，然后交给 nginx。
#
# 页面在启动时读 window.__MY_MARKET_CONFIG__（见 packages/web/src/runtime-config.ts），
# 所以同一份镜像可以在任何环境启动，只要这里注入的变量不同。
#
# 只写白名单里的键：/config.js 是公开文件，把容器环境原样倒进去会把任何
# 顺手加进 compose 的凭据一起公开。变量为空时不写——空值会把构建期已经
# 正确的值覆盖成空，结果是"少配一个变量"看起来像"登录坏了"。
set -eu

CONFIG_PATH="${CONFIG_PATH:-/usr/share/nginx/html/config.js}"
CONFIG_KEYS="VITE_API_BASE_URL VITE_OIDC_ISSUER VITE_OIDC_CLIENT_ID VITE_OIDC_REDIRECT_URI VITE_OIDC_SCOPE VITE_OIDC_REGISTRATION"

# JSON 转义：值来自部署配置，仍要按 JSON 规则转义，否则一个引号就能让
# config.js 语法错误、页面白屏。
json_escape() {
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/\t/\\t/g' -e 's/\r/\\r/g'
}

write_config() {
  printf 'window.__MY_MARKET_CONFIG__ = {'
  first=1
  for key in $CONFIG_KEYS; do
    eval "value=\${$key:-}"
    if [ -n "$value" ]; then
      if [ "$first" -eq 1 ]; then
        first=0
      else
        printf ','
      fi
      printf '"%s":"%s"' "$key" "$(json_escape "$value")"
    fi
  done
  printf '}\n'
}

write_config > "${CONFIG_PATH}.tmp"
# 原子替换：nginx 可能已经在一个并发请求里读这个文件。
mv "${CONFIG_PATH}.tmp" "${CONFIG_PATH}"

# 上游 host 由部署注入；没配就回落到 compose 的服务名。nginx 不展开环境
# 变量，所以这里用 envsubst 把模板渲染成实际配置——只替换这四个变量，
# nginx 自己的 $host / $scheme 必须原样保留。
EDGE_UPSTREAM="${EDGE_UPSTREAM:-commerce-edge:8080}"
TRADE_UPSTREAM="${TRADE_UPSTREAM:-trade-service:8080}"
QUERY_UPSTREAM="${QUERY_UPSTREAM:-query-api:18120}"
# AI gateway 与 query-api 共享 /v1 前缀（见 nginx.conf.template）。没有部署注入
# 时留空：envsubst 会渲染成 `proxy_pass http://;`，nginx 启动即报配置错误——
# 比一个能启动、却把模型调用悄悄转给 query-api 的配置更容易发现。
AI_UPSTREAM="${AI_UPSTREAM:-}"
export EDGE_UPSTREAM TRADE_UPSTREAM QUERY_UPSTREAM AI_UPSTREAM
envsubst '${EDGE_UPSTREAM} ${TRADE_UPSTREAM} ${QUERY_UPSTREAM} ${AI_UPSTREAM}' \
  < /etc/nginx/nginx.conf.template > /tmp/nginx.conf

exec nginx -c /tmp/nginx.conf -g 'daemon off;'
