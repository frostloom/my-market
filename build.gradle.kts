// 根构建脚本：只声明全仓共用的 Java 工具链与仓库约束，不含业务配置。
//
// Java 21 是精确工具链（不是语言级别）：用 toolchain 固定后，构建在任何装了
// 其他 JDK 的机器上都取 21，而不是悄悄跟随 JAVA_HOME。

plugins {
    base
}

allprojects {
    group = "com.frostloom.market"
    version = "0.1.0"
}

subprojects {
    apply(plugin = "java")

    extensions.configure<JavaPluginExtension> {
        toolchain {
            languageVersion = JavaLanguageVersion.of(21)
        }
    }

    tasks.withType<JavaCompile>().configureEach {
        options.encoding = "UTF-8"
        options.compilerArgs.addAll(listOf("-Xlint:all", "-Werror"))
    }

    tasks.withType<Test>().configureEach {
        useJUnitPlatform()
        // 测试失败要能看到真实断言，而不是被构建缓存吞掉。
        testLogging {
            events("failed")
            exceptionFormat = org.gradle.api.tasks.testing.logging.TestExceptionFormat.FULL
        }
    }
}
