# 前端静态托管镜像：把构建好的 dist 放进 nginx，并把部署配置写成 /config.js。
#
# 为什么要一个自定义镜像，而不是把 dist 直接塞进某个已有服务：
#
#  1. `import.meta.env` 在构建期就被内联，所以"构建时注入 OIDC 配置"等于
#     "每个环境重新构建一次镜像"。镜像里带的是占位 /config.js，入口脚本在
#     容器启动时用环境变量重写它——同一份镜像可以在任何环境启动。
#  2. 生产里页面和 API 同源（Java 服务没有 CORS），所以 nginx 既要托管
#     静态文件，也要按路径把 /api、/v1 转发到对应服务。转发规则集中在
#     一个 nginx.conf 里，而不是散落在每个应用的路由假设中。
#
# 构建上下文 = 仓库根：pnpm workspace 的 apps/* 与 packages/web 都要在。
ARG NODE_IMAGE=node:22-alpine
ARG NGINX_IMAGE=nginx:1.27-alpine

FROM ${NODE_IMAGE} AS build
WORKDIR /src
# pnpm 版本与根 package.json 的 packageManager 一致；corepack 在 Node 22 里
# 仍可启用，且不需要在镜像里 `npm i -g pnpm` 拉最新版。
RUN corepack enable
COPY package.json pnpm-workspace.yaml pnpm-lock.yaml ./
COPY apps ./apps
COPY packages ./packages
# 只要目标应用的依赖：workspace 里还有 browser-e2e（Playwright），装它会把
# 浏览器二进制拉进构建层。
ARG APP
RUN pnpm install --filter "./apps/${APP}" --filter "./packages/web" --frozen-lockfile
RUN pnpm --filter "./apps/${APP}" build

FROM ${NGINX_IMAGE}
# nginx 官方镜像默认以 root 起 master、降权跑 worker；这里改成非 root 运行，
# 与 Java/Go 服务一致，也让 readOnlyRootFilesystem 变得可行。
RUN apk add --no-cache gettext \
    && rm -f /etc/nginx/conf.d/default.conf \
    && mkdir -p /usr/share/nginx/html /var/cache/nginx /var/run \
    && chown -R nginx:nginx /usr/share/nginx/html /var/cache/nginx /var/run /etc/nginx

COPY deploy/docker/web-entrypoint.sh /usr/local/bin/web-entrypoint.sh
COPY deploy/docker/nginx.conf.template /etc/nginx/nginx.conf.template
RUN chmod 0755 /usr/local/bin/web-entrypoint.sh

ARG APP
COPY --from=build /src/apps/${APP}/dist /usr/share/nginx/html
# 占位文件：入口脚本在没有配置时保留它，页面于是回落到构建期取值。
COPY --from=build /src/apps/${APP}/public/config.js /usr/share/nginx/html/config.js

USER nginx
EXPOSE 8080
# 入口脚本写 config.js 之后 exec nginx，信号直达 master 进程。
ENTRYPOINT ["/usr/local/bin/web-entrypoint.sh"]
