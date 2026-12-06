// trade-service：购物车、库存、结算、订单、支付、履约、售后与对账。
//
// 它是库存与订单的唯一写入方。Plan 2 只建部署单元与健康面，不实现业务。
// 它依赖 commerce-core 的领域记录，方向与 ArchUnit 的 core→trade 规则一致。

plugins {
    java
    alias(libs.plugins.spring.boot)
}

dependencies {
    implementation(project(":services:commerce:commerce-core"))
    implementation(project(":libs:java:health-starter"))
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.jdbc)
    implementation(libs.micrometer.registry.prometheus)

    testImplementation(libs.junit.jupiter)
    testImplementation(libs.spring.boot.starter.test)
    testImplementation(libs.testcontainers.junit)
    testImplementation(libs.testcontainers.mysql)
    testImplementation(libs.mysql.connector.j)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
