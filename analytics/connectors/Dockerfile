# ClickHouse Kafka Connect Sink，固定版本 v1.7.0。
#
# 计划约束"首版 Kafka→ClickHouse 使用固定版本 Kafka Connect Sink"，所以这里
# 不是"装最新版"：镜像 tag、插件版本和 zip 的 SHA-256 三个值必须同时对上，
# 任何一项变化都会让构建失败，而不是悄悄换一个连接器。
#
# 基础镜像是 Confluent Platform 7.7.1（Connect API 3.x，JDK 17），与冻结的
# Kafka 3.7.0 兼容。插件只把官方 release zip 解压到独立目录，不覆盖 Connect
# 自带的转换器。
FROM alpine:3.20 AS plugin

ARG CLICKHOUSE_CONNECT_VERSION=1.7.0
ARG CLICKHOUSE_CONNECT_SHA256=3bbca83137793ff1f75485c4fc0a48ba74e4d5a0826e3e5304eb50bd20b573ab

RUN apk add --no-cache curl unzip \
 && curl -fsSL -o /tmp/plugin.zip \
      "https://github.com/ClickHouse/clickhouse-kafka-connect/releases/download/v${CLICKHOUSE_CONNECT_VERSION}/clickhouse-kafka-connect-v${CLICKHOUSE_CONNECT_VERSION}.zip" \
 && echo "${CLICKHOUSE_CONNECT_SHA256}  /tmp/plugin.zip" | sha256sum -c - \
 && mkdir -p /plugin \
 && unzip -q /tmp/plugin.zip -d /plugin \
 && rm /tmp/plugin.zip

FROM confluentinc/cp-kafka-connect:7.7.1

# CONNECT_PLUGIN_PATH is set by the compose file to include this directory.
COPY --from=plugin /plugin/clickhouse-kafka-connect-v1.7.0 /usr/share/java/clickhouse-kafka-connect
