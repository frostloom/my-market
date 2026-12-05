// telemetry-starter：W3C trace-context 的 Java 侧，不导出、不建第二套客户端。
//
// 导出由各服务已有的 Langfuse/OTLP 配置负责；这个模块只负责两件事：
// 从入站请求读 traceparent 继续同一条 trace，把 traceparent 写回出站请求。
// 它不引入 OTel SDK，因为引入就会变成第二个 exporter。

plugins {
    java
}

dependencies {
    testImplementation(libs.junit.jupiter)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
