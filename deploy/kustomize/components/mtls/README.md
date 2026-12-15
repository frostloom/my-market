# mTLS 服务身份组件

`components/mtls` 为服务间流量提供第二层身份：

- `Issuer/my-market-internal` 用集群命名空间内的 CA Secret `my-market-internal-ca` 签发服务证书。
- 每个 `Certificate` 只绑定一个服务 DNS 名（`mall-goods`、`mall-bff` 等），同时具备
  `server auth` 与 `client auth` 用途，并在到期前 7 天由 cert-manager 自动轮换。
- dev、canary 与 kind overlay 都引用该组件；kind overlay 通过 dev overlay 继承。

## 部署前置

目标集群需要先安装 cert-manager（CRD 与 webhook 就绪），并在业务命名空间创建 CA Secret。
CA 私钥由部署者生成并注入，不入库：

```bash
openssl req -x509 -newkey rsa:2048 -nodes \
  -keyout /tmp/my-market-ca.key -out /tmp/my-market-ca.crt -days 3650 \
  -subj "/CN=my-market-internal" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,cRLSign"

kubectl -n my-market-smoke create secret generic my-market-internal-ca \
  --from-file=tls.crt=/tmp/my-market-ca.crt \
  --from-file=tls.key=/tmp/my-market-ca.key
```

在 dev/canary 命名空间执行同样的 `kubectl create secret`，随后部署 overlay。

## 接入范围与验证

当前实际启用双向 TLS 的链路是 `mall-bff -> mall-goods:9111`：

- `mall-goods` 的 gRPC 服务加载 `mall-goods-tls` Secret，要求客户端证书由内部 CA 签发，
  且证书身份是 `GOODS_TLS_ALLOWED_CLIENTS` 列出的服务（默认部署中为 `mall-bff`）。
- `mall-bff` 的 `mall-goods` gRPC 客户端加载 `mall-bff-tls` Secret，校验服务端名称为
  `mall-goods`，并以 `mall-bff` 证书作为客户端身份。
- 证书与私钥每次握手从挂载目录读取；cert-manager 轮换 Secret 后，新连接使用新证书，
  既有连接继续使用已建立会话，服务进程无需重启。
- HTTP 健康探针保持明文可达，`grpc.health.v1.Health` 在完成 mTLS 握手后可用；
  业务 RPC 继续经过 `authcontext` 校验 OIDC Bearer token 与 audience，由应用层
  完成领域授权。
- 其余 `Certificate` 已随 overlay 签发，供对应服务接入时挂载；尚未挂载的服务继续由
  应用层身份校验保护。

本地/测试验证命令与结果记录在 `docs/evidence/mtls-kind-2026-12-15.md`。
