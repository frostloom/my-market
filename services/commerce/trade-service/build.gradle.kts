// trade-service：购物车、库存、结算、订单、支付、履约、售后与对账。
//
// 它是库存与订单的唯一写入方。Plan 2 只建部署单元与健康面，不实现业务。
// 它依赖 commerce-core 的领域记录，方向与 ArchUnit 的 core→trade 规则一致。

plugins {
    java
    alias(libs.plugins.spring.boot)
    // Billing 的 gRPC 契约与 Go 侧同源：contracts/proto 下由 Billing 契约引入的
    // 生成代码在这里编译，Java 不维护第二份 stub，也不写 Billing 的表。
    alias(libs.plugins.protobuf)
}

protobuf {
    protoc {
        artifact = "com.google.protobuf:protoc:${libs.versions.protobuf.get()}"
    }
    plugins {
        create("grpc") {
            artifact = "io.grpc:protoc-gen-grpc-java:${libs.versions.protocGenGrpcJava.get()}"
        }
    }
    generateProtoTasks {
        all().configureEach {
            plugins {
                create("grpc")
            }
        }
    }
}

sourceSets {
    main {
        proto {
            // 契约源唯一权威在 contracts/proto，与 gen/go 同源。
            srcDir(rootProject.file("contracts/proto"))
            // Billing 的契约仍在 pkg/proto，Go 侧从那里生成；这里引用同一份文件
            // 而不是复制，避免两份 stub 漂移。
            srcDir(rootProject.file("pkg/proto"))
        }
    }
}

dependencies {
    implementation(project(":services:commerce:commerce-core"))
    // 已验证的 Jwt → PrincipalContext，以及控制器注入主体的参数解析器。
    // 与 commerce-edge 是同一个实现，不再各自维护一份。
    implementation(project(":libs:java:security-starter"))
    implementation(project(":libs:java:health-starter"))
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.jdbc)
    // resource-server 拉 JWKS 并本地验签；Keycloak 不在每个请求的远程热路径上。
    implementation(libs.spring.boot.starter.oauth2.resource.server)
    // JDBC 驱动是运行期依赖：测试用 testImplementation 的驱动，bootJar 不会
    // 带上它，镜像里的进程会以 "Could not load JDBC driver class" 启动失败。
    runtimeOnly(libs.mysql.connector.j)
    implementation(libs.micrometer.registry.prometheus)
    // RocketMQ 5.x gRPC client: applications connect to the Proxy endpoint,
    // never directly to the NameServer address used by broker administration.
    implementation(libs.rocketmq.client.java)
    // Analytics fact relay publishes the shared envelope to Kafka.
    implementation(libs.kafka.clients)
    // Billing 履约/冲正的 gRPC 客户端依赖；与 commerce-core 的契约生成同版本。
    implementation(libs.protobuf.java)
    implementation(libs.grpc.protobuf)
    implementation(libs.grpc.stub)
    // The transport. Grpc.newChannelBuilder resolves a provider at runtime;
    // without this the jar starts only when Billing is *not* wired, and a
    // Billing-wired deployment dies with "No functional channel service
    // provider found". Test classpaths had it, so no test could see it.
    implementation(libs.grpc.netty.shaded)
    // 生成的 gRPC stub 引用 javax.annotation.Generated；Java 21 已不再内置它。
    compileOnly(libs.tomcat.annotations.api)

    testImplementation(libs.junit.jupiter)
    testImplementation(libs.spring.boot.starter.test)
    testImplementation(libs.spring.security.test)
    // The Billing integration tests stand up a real gRPC server in-process;
    // netty-shaded is the transport the production client will use too.
    testImplementation(libs.grpc.netty.shaded)
    testImplementation(libs.testcontainers.junit)
    testImplementation(libs.testcontainers.mysql)
    testImplementation(libs.mysql.connector.j)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

// PackagedGrpcTransportTest asserts on the artifact that ships, so the test
// depends on building it rather than hoping about task order.
tasks.named<Test>("test") {
    val bootJar = tasks.named<org.springframework.boot.gradle.tasks.bundling.BootJar>("bootJar")
    dependsOn(bootJar)
    systemProperty("trade.bootJar", bootJar.flatMap { it.archiveFile }.get().asFile.absolutePath)
}
