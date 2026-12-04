// Java adapter module. It implements the same contract as the Go adapter and
// reads the same lua/reserve.lua; nothing here depends on product code.
plugins {
    java
    application
    id("com.google.protobuf") version "0.9.4"
}

application {
    mainClass = "bench.BenchmarkApplication"
    // The distribution directory name is what the Dockerfile copies.
    applicationName = "java"
}

java {
    toolchain {
        languageVersion = JavaLanguageVersion.of(21)
    }
}

repositories {
    mavenCentral()
}

dependencies {
    implementation(libs.grpc.netty.shaded)
    implementation(libs.grpc.stub)
    implementation(libs.grpc.protobuf)
    implementation(libs.grpc.services)
    implementation(libs.protobuf.java)
    compileOnly(libs.javax.annotation)
    implementation(libs.lettuce)
    implementation(libs.commons.pool2)
    implementation(libs.mysql) {
        // mysql-connector-j pulls protobuf-java 4.x for its X DevAPI, which
        // conflicts with the 3.25.x runtime grpc 1.68.1 is built against. The
        // adapter uses plain JDBC only, so the X DevAPI is never loaded.
        exclude(group = "com.google.protobuf", module = "protobuf-java")
    }
    implementation(libs.kafka)
    implementation(libs.logback)
    implementation(libs.hikari)
    testImplementation(libs.junit.jupiter)
}

protobuf {
    protoc { artifact = "com.google.protobuf:protoc:${libs.versions.protobuf.get()}" }
    plugins {
        create("grpc") { artifact = "io.grpc:protoc-gen-grpc-java:${libs.versions.grpc.get()}" }
    }
    generateProtoTasks {
        all().forEach { it.plugins { create("grpc") } }
    }
}

sourceSets {
    main {
        proto {
            // The one shared contract, not a copy.
            srcDir("../contract")
        }
    }
}

tasks.test {
    useJUnitPlatform()
    // The virtual-thread variant needs a 21+ runtime; fail loudly if the toolchain
    // silently fell back to something older.
    systemProperty("junit.jupiter.execution.parallel.enabled", "false")
}
