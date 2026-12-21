# my-market 浏览器前端镜像：在 pnpm workspace 中构建指定应用，交由
# nginx-unprivileged 托管静态资源与同源 /api 代理。
#
# APP=customer-web | operations-web。构建上下文为仓库根目录。
ARG NODE_IMAGE=docker.m.daocloud.io/library/node:22-bookworm-slim
ARG NGINX_IMAGE=docker.m.daocloud.io/nginxinc/nginx-unprivileged:1.27-alpine

FROM ${NODE_IMAGE} AS build
WORKDIR /src
ARG APP=customer-web
RUN corepack enable

# 先复制 workspace 清单与锁文件，按冻结锁文件安装目标应用及其工作区依赖。
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml tsconfig.base.json ./
COPY apps/browser-e2e/package.json apps/browser-e2e/package.json
COPY apps/customer-web/package.json apps/customer-web/package.json
COPY apps/operations-web/package.json apps/operations-web/package.json
COPY packages/web/api-client/package.json packages/web/api-client/package.json
COPY packages/web/auth/package.json packages/web/auth/package.json
COPY packages/web/telemetry/package.json packages/web/telemetry/package.json
COPY packages/web/test-utils/package.json packages/web/test-utils/package.json
COPY packages/web/ui/package.json packages/web/ui/package.json
RUN pnpm install --frozen-lockfile --filter @my-market/${APP}...

COPY apps apps
COPY packages packages
COPY docs/design-v2/assets docs/design-v2/assets
RUN pnpm --filter @my-market/${APP} build

FROM ${NGINX_IMAGE}
ARG APP=customer-web
COPY --from=build /src/apps/${APP}/dist/ /usr/share/nginx/html/
COPY deploy/docker/nginx/api-proxy.conf /etc/nginx/snippets/api-proxy.conf
COPY deploy/docker/nginx/ws-proxy.conf /etc/nginx/snippets/ws-proxy.conf
COPY deploy/docker/nginx/${APP}.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
