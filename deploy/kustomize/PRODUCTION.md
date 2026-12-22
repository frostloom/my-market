# 生产 Kustomize 清单接入清单

目标生产集群按本清单从 `deploy/kustomize/base` 组装 overlay，并逐项验证后再接收流量。仓库中的 `overlays/dev`、`overlays/canary`、`overlays/kind` 使用可变 tag，供本地与快速验证使用；生产 overlay 使用不可变 digest 与目标集群提供的托管依赖。

## 1. 不可变镜像 Digest

生成生产 overlay 的 `kustomization.yaml`，为每个工作负载（以及启用 worker 时的 `mall-order-worker`）写 `newImage` 指向 registry 中的 digest：

```yaml
images:
  - name: my-market/commerce-edge
    newImage: registry.example.com/my-market/commerce-edge@sha256:<digest>
  - name: my-market/commerce-core
    newImage: registry.example.com/my-market/commerce-core@sha256:<digest>
  - name: my-market/trade-service
    newImage: registry.example.com/my-market/trade-service@sha256:<digest>
  # 其余 gateway、query-api、billing、router、agent、reconciler、
  # behavior-collector、mall-goods、mall-order、mall-bff、agent-subagents、
  # mall-seckill、mall-seckill-consumer、customer-web、operations-web 同样处理
```

渲染后校验所有镜像均由 digest 固定，并执行生产清单预检（digest、副本数、托管依赖、迁移镜像一致、mTLS 与 MySQL 备份组件）：

```bash
kubectl kustomize deploy/kustomize/overlays/prod > /tmp/prod.yaml
bash scripts/verify-image-digests.sh /tmp/prod.yaml
python3 scripts/verify-prod-manifest.py /tmp/prod.yaml
bash scripts/prod-k8s-acceptance.sh /tmp/prod.yaml
```

同时确认 `commerce-migrate` Job 使用 `commerce-edge` 的同一 digest；迁移 Job 会按 Flyway 顺序应用 `commerce-core` 与 `trade-service` 的新迁移（当前商品品类为 `V16__product_category.sql`），执行前按生产变更流程完成备份与版本核对。

## 2. 托管数据组件与持久化

生产环境由托管服务或独立 chart 提供 MySQL、Redis、Kafka、RocketMQ、ClickHouse、Keycloak 与对象存储；`overlays/kind` 中的单副本 smoke 依赖与 emptyDir 只用于本地验证。在目标 overlay 中通过外部 Secret 注入 `commerce-db`、`go-service-db`、`gateway-tokens`、`commerce-callback`、`commerce-channels`、`commerce-analytics`、`clickhouse-credentials`、`media-s3-credentials` 等真实凭据，并按 `components/mtls/README.md` 提供 CA Secret 与 cert-manager。

## 3. 定时备份与恢复

启用 `components/mysql-backup`，提供 `mysql-backup` Secret（`host`、`username`、`password`）与 PVC StorageClass/容量 patch。首次启用后手动触发一次 Job 并执行恢复演练：

```bash
kubectl -n "$NAMESPACE" create job --from=cronjob/mysql-backup mysql-backup-drill
kubectl -n "$NAMESPACE" logs job/mysql-backup-drill
```

恢复步骤见 `deploy/kustomize/components/mysql-backup/README.md` 与 `ops/observability/backup/restore-drill.md`；把实测备份时间、恢复耗时与行数比对写入演练记录。

## 4. 可选订单 Worker

目标环境提供 RocketMQ Proxy 与 `mallmq-credentials` Secret（`endpoint`、`plaintext`、`access-key`、`secret-key`）后，在 overlay 启用 `components/order-worker`。该组件把 `mall-order` 的 `ORDER_TASK_TRANSPORT` 切到 `rocketmq` 并部署独立 `mall-order-worker`；确认两个 Deployment Ready、worker `/healthz` 返回 `ok` 且订单任务都由 RocketMQ 消费者处理。回滚时移除组件并重新 apply，`mall-order` 恢复 legacy 传输。

## 5. 可观测性与 SLO

在目标集群部署 Prometheus、Grafana、Jaeger/OTel Collector 与 Langfuse，并配置集群内/外部域名 Ingress、TLS 与访问控制：

- 将 `ops/observability/alerts.yaml` 作为 `PrometheusRule` 应用到集群，确认 Prometheus 加载成功并配置 Alertmanager 路由。
- 导入 `ops/observability/dashboards/platform.json` 到 Grafana，核对数据源 uid `prometheus`。
- 验证 `ops/runbooks/*.md` 中的 Runbook 路径可从告警跳转；对 `HTTPErrorRateHigh`、`RocketMQ` 积压、`MySQLUnavailable`、`ClickHouseUnavailable`、`LangfuseExporterDropping` 做一次告警演练。
- 按 `ops/runbooks/clickhouse-upgrade.md` 安排 ClickHouse 迁移与升级，升级前做恢复演练并记录 RPO/RTO。

## 6. 媒体对象存储与 CDN

默认 `MARKET_MEDIA_STORAGE=jdbc` 将不超过 2 MiB 的图片字节保存在 MySQL `media_object`。生产大流量场景在目标 overlay 中 patch `commerce-config` 并注入 `media-s3-credentials` Secret（`access-key`、`secret-key`）：

```yaml
data:
  MARKET_MEDIA_STORAGE: s3
  MARKET_MEDIA_S3_ENDPOINT: https://s3.example.internal
  MARKET_MEDIA_S3_BUCKET: my-market-media
  MARKET_MEDIA_S3_REGION: cn-north-1
  MARKET_MEDIA_S3_PREFIX: media
  MARKET_MEDIA_S3_TIMEOUT_SECONDS: "5"
```

- 端点使用 `http` 或 `https` 且按 path-style 访问；桶和最小权限凭据由对象存储服务提供，出口策略放行 Commerce Edge 到该端点。
- 迁移 Job 会自动执行 `V15__media_object_external_storage.sql` 将 `bytes` 改为可空；旧行仍可回退读取。启用后验证上传（JWT）、读取（公开 capability）、跨 Edge 副本读取与对象删除策略。
- 对外 URL 保持 `/api/media/<id>`；CDN 可在客户站/运营站同源路径前缓存图片响应，上传与 413 规则仍由 Edge 执行。
