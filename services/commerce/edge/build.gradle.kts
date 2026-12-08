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

// The two modules keep their migrations in their own resources, where each
// module's tests apply them directly. Flyway needs them as one directory per
// module, so this source set copies them into the jar under
// `db/migration/core` and `db/migration/trade` at build time. The files are
// not duplicated in the repository: the module resource is the authority, and
// a missing migration is a build failure, not a stale copy.
val migrations by sourceSets.creating
dependencies {
    // Edge 聚合 commerce-core 的领域/应用服务；它自己不持有业务规则。
    // 方向是 edge → core，与 ArchUnit 禁止的 core → trade 相反。
    implementation(project(":services:commerce:commerce-core"))
    implementation(project(":libs:java:security-starter"))
    implementation(libs.spring.boot.starter.jdbc)
    // JDBC 驱动是运行期依赖：commerce-core 只声明 starter，测试里由
    // testImplementation 提供驱动，bootJar 却不会带上它——镜像里的进程会以
    // "Could not load JDBC driver class" 启动失败。部署单元负责自己的驱动。
    runtimeOnly(libs.mysql.connector.j)
    implementation(project(":libs:java:health-starter"))
    implementation(libs.spring.boot.starter.web)
    // WebSocket is the realtime delivery seam only: a message is stored in MySQL
    // first, and the socket carries a copy. The dependency lives in edge because
    // it is an adapter, not a domain concern.
    implementation(libs.spring.boot.starter.websocket)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.oauth2.resource.server)
    implementation(libs.micrometer.registry.prometheus)
    // Flyway applies the schema at deploy time. The migration entry point
    // (CommerceMigration.main) runs before the service starts; the service
    // accounts hold no DDL grant.
    implementation(libs.flyway.core)
    implementation(libs.flyway.mysql)

    testImplementation(libs.junit.jupiter)
    testImplementation(libs.spring.boot.starter.test)
    testImplementation(libs.spring.security.test)
    // The workspace authority is proven against a real MySQL: the default
    // workspace lookup is a query, and the "one default per subject" rule is a
    // transaction, neither of which an in-memory fake would test.
    testImplementation(libs.testcontainers.junit)
    testImplementation(libs.testcontainers.mysql)
    testImplementation(libs.mysql.connector.j)
    // The migration test needs the modules' real migration files, which the
    // `migrations` source set below adds to the test runtime classpath.
    testRuntimeOnly(files(sourceSets["migrations"].output))
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

// Copy each module's migrations into the migration source set's output, once,
// at the path Flyway's location names them.
tasks.register<Copy>("copyCoreMigrations") {
    from(rootProject.file("services/commerce/commerce-core/src/main/resources/db/migration"))
    into(migrations.output.resourcesDir!!.resolve("db/migration/core"))
    include("*.sql")
}

tasks.register<Copy>("copyTradeMigrations") {
    from(rootProject.file("services/commerce/trade-service/src/main/resources/db/migration"))
    into(migrations.output.resourcesDir!!.resolve("db/migration/trade"))
    include("*.sql")
}

tasks.named("processMigrationsResources") {
    dependsOn("copyCoreMigrations", "copyTradeMigrations")
}

// The copy above feeds the test runtime, but the migration entry point runs
// from this module's bootJar — so the SQL has to be inside the jar too. A
// source set that only the test classpath sees made Flyway report "No
// migrations found on disk" and the Job exit 0 against an empty schema.
sourceSets["main"].resources.srcDir(files(migrations.output.resourcesDir!!))
tasks.named("processResources") {
    dependsOn("copyCoreMigrations", "copyTradeMigrations")
}

// PackagedMigrationsTest reads the artifact that actually ships, not a path it
// guesses: the property points at this module's bootJar, and building it is a
// prerequisite of the test rather than a hope about task order.
tasks.named<Test>("test") {
    val bootJar = tasks.named<org.springframework.boot.gradle.tasks.bundling.BootJar>("bootJar")
    dependsOn(bootJar)
    systemProperty("edge.bootJar", bootJar.flatMap { it.archiveFile }.get().asFile.absolutePath)
}
