// commerce-core 与三个部署单元的依赖契约：
//
//   - edge 与 trade-service 都是它的消费者，所以领域记录（account/*）放在这里；
//   - 它的测试把 trade-service 放进 testClasspath，ArchUnit 的 core→trade 规则
//     才有"远端"可看——否则 should() 那一半永远是空的；
//   - 健康面来自 health-starter，三个部署单元共用同一份 fail-closed 检查；
//   - Java 契约由 contracts/proto 生成：与 gen/go 同一份源，不手工维护第二份。
//
// 依赖只引到 starter 级；具体库版本全部来自 gradle/libs.versions.toml。

plugins {
    java
    alias(libs.plugins.spring.boot)
    alias(libs.plugins.protobuf)
}

protobuf {
    // 契约源唯一权威在 contracts/proto，与 gen/go 同源。
    protoc {
        artifact = "com.google.protobuf:protoc:${libs.versions.protobuf.get()}"
    }
    plugins {
        // grpc 插件与 grpc 运行时同版本，否则生成的 stub 与库 API 对不上。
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

// 源目录默认是 src/main/proto；契约不复制到模块里，直接指向仓库级权威目录。
sourceSets {
    main {
        proto {
            srcDir(rootProject.file("contracts/proto"))
        }
    }
}

dependencies {
    implementation(project(":libs:java:health-starter"))
    implementation(libs.spring.boot.starter.web)
    implementation(libs.spring.boot.starter.actuator)
    implementation(libs.spring.boot.starter.validation)
    implementation(libs.micrometer.registry.prometheus)
    // The coupon ledger's JDBC adapter; commerce-core owns the coupon authority.
    implementation(libs.spring.boot.starter.jdbc)
    // 生成代码的编译期依赖。
    implementation(libs.protobuf.java)
    implementation(libs.grpc.protobuf)
    implementation(libs.grpc.stub)
    compileOnly(libs.tomcat.annotations.api)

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
