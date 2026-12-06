// commerce-edge：面向顾客的入口服务。Plan 2 只建认证接缝，不含商城业务。
//
// 它消费 security-starter：resource-server 拉 JWKS 并本地验签，starter 把
// 已验证的 Jwt 映射成 PrincipalContext。Keycloak 不在每个请求的远程热路径上。
// health-starter 提供两个探针与 fail-closed readiness。
//
// Spring Boot 插件只用来产出可执行 bootJar（镜像入口）；依赖版本仍全部来自
// 版本目录，没有引入 Boot 的依赖管理。

plugins {
    java
    alias(libs.plugins.spring.boot)
}

dependencies {
    // Edge 聚合 commerce-core 的领域/应用服务；它自己不持有业务规则。
    // 方向是 edge → core，与 ArchUnit 禁止的 core → trade 相反。
    implementation(project(":services:commerce:commerce-core"))
    implementation(project(":libs:java:security-starter"))
    implementation(libs.spring.boot.starter.jdbc)
    implementation(project(":libs:java:health-starter"))
    implementation(libs.spring.boot.starter.web)
    // WebSocket is the realtime delivery seam only: a message is stored in MySQL
    // first, and the socket carries a copy. The dependency lives in edge because
    // it is an adapter, not a domain concern.
    implementation(libs.spring.boot.starter.websocket)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.oauth2.resource.server)
    implementation(libs.micrometer.registry.prometheus)

    testImplementation(libs.junit.jupiter)
    testImplementation(libs.spring.boot.starter.test)
    testImplementation(libs.spring.security.test)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
