// security-starter：把已验证的 JWT 映射成 PrincipalContext。
//
// 这是 libs/go/authcontext 的 Java 对应物。两个实现必须给出同一个身份：
// 同一个 subject、同样的四个平台角色、同样的服务账号判定。这里不做验签——
// 验签由 Spring Security 的 oauth2-resource-server 完成（它拉 JWKS 并缓存），
// 这个模块只负责把已验证的 Jwt 变成领域代码能用的形状。
//
// 它还不是共享库的推广：java-build-standard.md 规定 libs/java/* 至少要有两个
// 真实消费者才抽取。Plan 2 Task 3 只有 commerce-edge 一个消费者，所以先作为
// 最小实现存在，等第二个消费者出现再决定接口。

plugins {
    java
}

dependencies {
    // Jwt 类型来自 jose；只编译期需要它，运行时的验签由各服务自己的
    // resource-server 配置负责。
    implementation(libs.spring.security.oauth2.jose)

    testImplementation(libs.junit.jupiter)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
