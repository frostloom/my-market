// commerce-core 与三个部署单元的依赖契约：
//
//   - edge 与 trade-service 都是它的消费者，所以领域记录（account/*）放在这里；
//   - 它的测试把 trade-service 放进 testClasspath，ArchUnit 的 core→trade 规则
//     才有"远端"可看——否则 should() 那一半永远是空的；
//   - 健康面来自 health-starter，三个部署单元共用同一份 fail-closed 检查。
//
// 依赖只引到 starter 级；具体库版本全部来自 gradle/libs.versions.toml。

plugins {
    java
    alias(libs.plugins.spring.boot)
}

dependencies {
    implementation(project(":libs:java:health-starter"))
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.validation)
    implementation(libs.micrometer.registry.prometheus)

    testImplementation(project(":services:commerce:trade-service"))
    testImplementation(libs.junit.jupiter)
    testImplementation(libs.archunit.junit5)
    testImplementation(libs.spring.boot.starter.test)
    testImplementation(libs.testcontainers.junit)
    testImplementation(libs.testcontainers.mysql)
    testImplementation(libs.mysql.connector.j)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

tasks.test {
    // 账户映射是纯单元测试：不连 Keycloak、不连数据库。
    // 需要真实服务的测试由各自任务显式声明前置条件。
    useJUnitPlatform()
    // realm 导出是仓库里的真实文件，测试要按仓库根定位它，不能依赖
    // Gradle 的工作目录布局。
    systemProperty("repoRoot", rootProject.projectDir.absolutePath)
}
