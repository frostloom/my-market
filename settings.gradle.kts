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
// 目录已预留，但这里不 include，避免空模块进入构建图。
