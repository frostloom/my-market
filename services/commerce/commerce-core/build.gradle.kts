// commerce-core：领域与账户映射。无业务 API（Plan 2 只建基础）。
//
// 依赖只引到 starter 级；具体库版本全部来自 gradle/libs.versions.toml。

plugins {
    java
}

dependencies {
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.validation)

    testImplementation(libs.junit.jupiter)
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
