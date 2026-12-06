// security-starter：把已验证的 JWT 映射成 PrincipalContext。
//
// 这是 libs/go/authcontext 的 Java 对应物。两个实现必须给出同一个身份：
// 同一个 subject、同样的四个平台角色、同样的服务账号判定。这里不做验签——
// 验签由 Spring Security 的 oauth2-resource-server 完成（它拉 JWKS 并缓存），
// 这个模块只负责把已验证的 Jwt 变成领域代码能用的形状。
//
// 两个真实消费者：commerce-edge（商家与消息入口）和 trade-service（购物、结算、
// 支付、售后）。第二个消费者出现后，参数解析器也随之下沉到这里——它是"控制器
// 怎么拿到已验证主体"的唯一实现，两份拷贝会漂移。

plugins {
    java
}

dependencies {
    // Jwt 类型来自 jose；只编译期需要它，运行时的验签由各服务自己的
    // resource-server 配置负责。
    implementation(libs.spring.security.oauth2.jose)
    // HandlerMethodArgumentResolver 与 MethodParameter 来自 webmvc。
    implementation(libs.spring.boot.starter.web)
    // 自动配置类用 @ConditionalOnClass / @AutoConfiguration。
    implementation(libs.spring.boot.starter.actuator)

    testImplementation(libs.junit.jupiter)
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}
