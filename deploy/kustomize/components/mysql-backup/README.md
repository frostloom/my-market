# 定时 MySQL  منطقي备份组件

该 Kustomize 组件为三个业务库（`commerce`、`market`、`ai_gateway`）提供每日 02:00 的逻辑备份 CronJob，将明文 SQL 写入 `mysql-backup` PVC，并清理超过 7 天的旧文件。

## 启用方式

在目标环境 overlay 中引入组件，并提供备份账号 Secret 与存储配置：

```yaml
components:
  - ../../components/mysql-backup
```

部署前创建 `mysql-backup` Secret（`host`、`username`、`password` 三个键），账号至少具备 `SELECT`、`LOCK TABLES`、`SHOW VIEW`、`TRIGGER`、`EVENT`、`PROCESS` 权限。按数据规模 patch PVC 容量与 StorageClass。若 MySQL 位于集群内并启用了 ingress NetworkPolicy，需额外放行标签为 `app.kubernetes.io/name: mysql-backup` 的 Pod 访问 3306。

## 恢复步骤

1. 在隔离命名空间或新库中创建目标实例，停止写入流量。
2. 将备份文件复制到可执行 `mysql` 客户端的位置，例如：
   `kubectl cp <namespace>/<backup-pod>:/backup/mysql-<timestamp>.sql ./mysql-backup.sql`
3. 导入并核对表与行数：
   `mysql -h "$MYSQL_HOST" -u "$MYSQL_USER" -p < ./mysql-backup.sql`
4. 启动应用连接恢复库，核对 Flyway 历史表和关键业务表行数，再切回流量。

实际定时调度、备份文件保留与恢复演练在目标环境启用组件后执行并记录到 `ops/observability/backup/restore-drill.md`。
