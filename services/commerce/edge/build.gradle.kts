// commerce-edge：面向顾客的入口服务。Plan 2 只建认证接缝，不含商城业务。
//
// 它消费 security-starter：resource-server 拉 JWKS 并本地验签，starter 把
// 已验证的 Jwt 映射成 PrincipalContext。Keycloak 不在每个请求的远程热路径上。

plugins {
    java
}

dependencies {
    implementation(project(":libs:java:security-starter"))
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.oauth2.resource.server)

    testImplementation(libs.junit.jupiter)
    testImplementation(libs.spring.boot.starter.test)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
