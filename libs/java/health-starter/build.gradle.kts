// health-starter：readiness 的 fail-closed 配置检查与两个探针端点。
//
// 三个部署单元（edge / commerce-core / trade-service）在启动时都需要同一件事：
// 必需的配置键缺失时 readiness 报 DOWN，而不是先报 UP 再让流量打进来。
// 三个消费者在同一个提交里出现，满足 java-build-standard.md 的"至少两个真实
// 消费者才抽取"。

plugins {
    java
}

dependencies {
    // @RestController 与 ResponseEntity 来自 web；HealthIndicator 来自 actuator。
    // 消费者本来就依赖这两个 starter，这里再带一份不会改变其版本。
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)

    testImplementation(libs.junit.jupiter)
    // ApplicationContextRunner: the starter's own job is wiring, and the only
    // way to prove it picks up the host service's datasource is to build a
    // context with one in it.
    testImplementation(libs.spring.boot.starter.test)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
