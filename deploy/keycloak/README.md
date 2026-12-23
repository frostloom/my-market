# 本地 Keycloak

Plan 2 Task 2 的本地身份服务。Keycloak 是唯一的授权服务器：登录、MFA、
Token、Session 与 JWKS 都由它提供，Commerce 不自研任何一套。

## 起停

```bash
export KC_BOOTSTRAP_ADMIN_PASSWORD='<选一个本地密码>'
bash scripts/dev/seed-keycloak.sh
```

停止并删除全部本地状态：

```bash
bash scripts/dev/seed-keycloak.sh down
```

`start-dev` 用 H2 内存库：停掉即清空。这只适用于本地开发；任何共享环境
必须用 `start --optimized` 配外部数据库，本仓库不提供那条路径的配置。

## Realm 里有什么

`realm/my-market-realm.json` 由 Keycloak 启动时导入，包含：

| 对象 | 内容 |
|---|---|
| realm roles | `customer`、`merchant-user`、`platform-operator`、`admin` |
| 默认角色 | `customer`——新用户不需要额外授权就能买东西 |
| client `commerce-edge` | 公开客户端，Authorization Code + PKCE（S256），无隐式流、无密码流 |
| client `commerce-edge-service` | 机密客户端，仅 Service Account，用于服务间身份 |
| login theme `my-market` | 按买家/商家区分的淘宝风注册与登录主题，默认中文（`zh-CN`） |
| user profile | 买家填昵称；商家额外填联系人姓名、联系电话、店铺名称（`shopName`、`contactPhone` 通过 protocol mapper 写入 token，用于入驻页预填） |

**Realm 里没有 secret。** 机密客户端的 secret 在 Keycloak 首次启动时生成，
之后从管理台或 Admin API 读取；它不进仓库，也不进这份导出。导出文件里如果
出现 secret 字段，那是错误的，应当删掉而不是填一个占位值——Keycloak 会把
占位字符串当成真 secret 使用。

**重建容器会轮换这个 secret。** `start-dev` 用 H2 内存库，重建容器等于全新
导入一次 realm，`commerce-edge-service` 会拿到一个新 secret。而 mall 的
`mall-bff` / `mall-order` / `mall-seckill-consumer` 从 `deploy/compose/.env`
的 `MARKET_SERVICE_CLIENT_SECRET` 读旧值，重建后它们换不到服务 token：
**BFF 对下游 gRPC 的每次调用都会 401**，表现是业务接口莫名失败、日志里只有
一行 `401`。

重建 Keycloak 之后必须把 `.env` 里的 secret 写回 realm（或反过来把新 secret
写进 `.env` 并重建依赖它的服务）。写回命令（secret 只经 stdin，不进 argv）：

```bash
docker exec my-market-mall-bff-1 cat /tmp/svc-secret | docker exec -i my-market-keycloak-1 sh -c '
  K=/opt/keycloak/bin/kcadm.sh
  $K config credentials --server http://localhost:8080 --realm master \
    --user "$KC_BOOTSTRAP_ADMIN_USERNAME" --password "$KC_BOOTSTRAP_ADMIN_PASSWORD" >/dev/null 2>&1
  $K update clients/<client-uuid> -r my-market -s "secret=$(cat)"'
```

（`/tmp/svc-secret` 是从容器环境里暂存出来的 0600 文件，用完删掉。）


## 身份模型

- 自助注册页面让用户选择买家或商家；Keycloak 自助注册只签发默认的
  `customer` 角色。商家注册后进入入驻申请，实际店铺权限由领域数据中的成员关系
  决定；平台运营账号只能由管理员用 `scripts/dev/provision-operator.sh` 开通，
  并要求 TOTP。
- `subject_id` 是 Keycloak 的 `sub`，realm 内唯一。Commerce 只保存这个引用
  和自己的业务数据，不保存密码、不保存 token。
- `workspace_id` 只表示 AI 的 Key、余额、套餐与账单隔离单位，不是所有权。
  普通实体商品买家不需要 workspace。
- 店铺角色（OWNER、STAFF）**不进 token**：它们是 `ShopMembership`，每次请求
  从领域数据解析。把店铺角色写进 JWT 会让"移除成员"要等到 token 过期才生效。

## 登录主题

注册与登录页由 `themes/my-market` 提供，继承 Keycloak 26 的 `keycloak.v2`
模板，复用应用注册页的纯色品牌色块、商品摄影、白色表单卡片与买家橙色 / 商家松绿色主按钮。主题包含：
`login/template.ftl`、`login/register.ftl`、`login/field.ftl`、
`login/user-profile-commons.ftl`、中文消息覆盖、样式与本地静态资源。

两个本地 compose 直接挂载 `./themes/my-market` 到
`/opt/keycloak/themes/my-market`；Kind overlay 从 `keycloak-theme`
ConfigMap 挂载同一组文件。修改主题后同步 ConfigMap 并重启或等待主题刷新即可。

Kind 环境创建主题 ConfigMap：

主题包含两张主图；使用 `apply --server-side` 可以避免客户端 apply 写入超限的
`last-applied-configuration` 注解。

```bash
theme_args=()
while IFS= read -r theme_file; do
  theme_args+=("--from-file=$(basename "$theme_file")=$theme_file")
done < <(find deploy/keycloak/themes/my-market/login -type f | sort)
kubectl -n my-market-smoke create configmap keycloak-theme \
  "${theme_args[@]}" --dry-run=client -o yaml |
  kubectl apply --server-side --field-manager=my-market-keycloak-theme --force-conflicts -f -
```

## 为什么会话 cookie 带 `Secure`，而 http 仍然可用

本地 compose 只把 8080 绑在 `127.0.0.1`，走的是明文 http。Keycloak 26 仍然给
会话 cookie 打 `Secure` 标记：它的 `SecureContextResolver` 把回环地址当作
"安全上下文"（浏览器也是这么做的——`http://127.0.0.1` 属于 trustworthy
origin，Secure cookie 照常收发）。所以浏览器里走 `http://127.0.0.1:8080`
一切正常。

**写脚本时要注意**：Python `http.cookiejar`、curl 之类严格按 RFC 处理 cookie
的客户端不会在明文连接上回传 `Secure` cookie，登录会卡在
`cookie_not_found`。这不是 Keycloak 配置错误，也不要为此去关
`spi-cookie-secure`（26.4.2 已经不认这个开关）。用真实浏览器验收，或者在
测试客户端里显式允许把 Secure cookie 发到回环 http 地址。

## issuer 是钉死的，两套环境两个 issuer

`KC_HOSTNAME` 决定 token 里的 `iss`，与请求从哪个地址进来无关。不钉的时候，
同一个 realm 经 `127.0.0.1:8080` 和 `keycloak:8080` 各签发一套 `iss`，服务按
其中一套验签，另一套 token 全部 401——token 本身有效、`aud` 也对，只有 `iss`
不匹配，排查起来很费时间。

| 用哪份 compose | `KC_HOSTNAME` | 谁用它 |
|---|---|---|
| `deploy/keycloak/compose.yml`（本目录） | `http://127.0.0.1:8080` | 宿主浏览器、宿主脚本、`tools/authsmoke` |
| `deploy/compose/docker-compose.yml` 的 `keycloak` | `http://keycloak:8080` | 栈内所有服务（Go 的 `MARKET_OIDC_ISSUER`、Java 的 `issuer-uri`） |

**两套签发的 token 不通用**：宿主环境签的 token 拿给栈内服务会被拒（`iss` 是
127.0.0.1），反过来也一样。这是有意的——一个环境一个 issuer，比让两个地址
都"碰巧能用"更可预测。需要从宿主动栈内服务做 E2E 时，用栈内 Keycloak 的
issuer 地址签发：在 `deploy/compose` 的网络里起一个客户端，或用
`MARKET_OIDC_ISSUER=http://keycloak:8080/...` 的容器内脚本。

**共享环境**必须走 TLS：`--proxy-headers` + 真实证书终止，或者直接 https
暴露。端口只绑回环是本地这份 compose 唯一的补偿控制，改端口映射前先想清楚。

## MFA

`platform-operator` 与 `admin` 必须配置 TOTP 才能完成登录；`customer` 首版
不强制。策略在 realm 的 `otpPolicy` 与浏览器流里，不在应用代码里——应用只
校验 token，不重复实现一遍 MFA 判断。

## 本地验收

只读地确认 OIDC 元数据：

```bash
curl -fsS http://127.0.0.1:8080/realms/my-market/.well-known/openid-configuration
```

完整 Smoke（Authorization Code + PKCE、Refresh、Logout、Client Credentials、
JWKS，外加三条反向断言：无 verifier 的 code、密码流、shop 角色不进 token）
一条命令跑完，脚本自己起环境、建一次性用户、跑完拆环境：

```bash
bash scripts/dev/oidc/run-smoke.sh
```

它输出的 17 条断言全部 PASS 才算过。密码随机生成，只写在 `mktemp -d` 的
0600 文件里，随环境一起删除。

`deploy/keycloak/README.md` 里说明的 cookie 行为也适用于脚本：Keycloak 会把
回环地址当作安全上下文，因此会话 cookie 带 `Secure`。Python 的
`http.cookiejar` 默认拒绝在明文连接上回传这种 cookie，`oidc_smoke.py` 显式
放宽了这一点（只对 `127.0.0.1`/`localhost`/`::1`），浏览器则本来就会这么发。
