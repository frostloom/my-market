pluginManagement {
    repositories {
        gradlePluginPortal()
        mavenCentral()
    }
}

dependencyResolutionManagement {
    // 只允许版本目录与 settings 声明的仓库；模块脚本不得自带仓库，
    // 否则同一依赖可能从不同源解析出不同产物。
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        mavenCentral()
    }
}

rootProject.name = "my-market"

// 每部署单元一个 Gradle Module。modules/ 是领域组织，不新增部署单元。
include(":services:commerce:edge")
include(":services:commerce:commerce-core")
include(":services:commerce:trade-service")

// 共享库在至少两个真实消费者出现前不抽取（java-build-standard.md）。
// 例外：security-starter 目前只有一个消费者（commerce-edge），先按该标准
// 的"第一消费者用服务内实现"以最小模块存在；第二个消费者出现时再决定
// 是提升为正式共享库还是收回。其余 starter 目录仍不 include。
include(":libs:java:security-starter")
include(":libs:java:telemetry-starter")
// health-starter 有三个消费者（edge / commerce-core / trade-service），
// 满足"至少两个真实消费者"的门槛。
include(":libs:java:health-starter")
