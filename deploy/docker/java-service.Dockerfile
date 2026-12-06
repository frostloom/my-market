# Java 服务通用镜像：多阶段构建，运行层只带 JRE 与 jar。
#
# 构建上下文 = 仓库根（Gradle 需要 settings.gradle.kts / gradle/ / libs/ / services/）。
# SVC 是 Gradle 模块路径，由 deploy/kustomize 的 kustomization 传入：
#   :services:commerce:edge | :services:commerce:commerce-core | :services:commerce:trade-service
#
# 镜像钉在精确 tag 上：`latest` 会让两台机器构建出不同的运行层。
# 国内网络不可达 docker.io 时用 daocloud 镜像源；ARG 默认值可覆盖。
ARG JDK_IMAGE=eclipse-temurin:21-jdk
ARG JRE_IMAGE=eclipse-temurin:21-jre

FROM ${JDK_IMAGE} AS build
WORKDIR /src
# 先只拷构建定义，让依赖解析层在源码变更时仍然命中缓存。
COPY gradlew settings.gradle.kts build.gradle.kts ./
COPY gradle ./gradle
COPY libs/java ./libs/java
# Java 契约由 contracts/proto 生成（与 gen/go 同一份源），构建需要它。
COPY contracts/proto ./contracts/proto
# trade-service 还编译 Billing 的契约：它的源在 pkg/proto，Go 侧从同一份生成。
COPY pkg/proto ./pkg/proto
COPY services/commerce ./services/commerce
ARG SVC
# --no-daemon：容器里没有常驻守护进程的意义，且守护进程会占住构建层内存。
RUN ./gradlew --no-daemon :${SVC}:bootJar
# 模块名到产物路径：Gradle 的 build 目录布局由模块名决定。
# `-plain.jar` 是不带依赖的普通 jar（bootJar 关闭 jar 任务失败时的副产物），
# 它不是入口；按名字排除，而不是依赖"只有一个 jar"的假设。
RUN mkdir -p /out \
    && find services/commerce -path '*/build/libs/*.jar' ! -name '*-plain.jar' -exec cp {} /out/app.jar \; \
    && test -s /out/app.jar

FROM ${JRE_IMAGE}
# 非 root 运行：镜像被攻破时进程拿不到宿主用户的权限。
RUN useradd --system --uid 10001 --create-home app
USER 10001
WORKDIR /app
COPY --from=build /out/app.jar /app/app.jar
# 端口由 kustomize 的 Deployment 声明；这里只做文档化，不绑定。
EXPOSE 8080
ENTRYPOINT ["java", "-XX:MaxRAMPercentage=75", "-jar", "/app/app.jar"]
