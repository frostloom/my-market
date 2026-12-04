// Self-contained Gradle build for the Java adapter. It does not depend on any
// future product Java root project; the plan requires the benchmark to be able
// to run on its own.
rootProject.name = "polyglot-bench"
include(":java")

// The adapter targets Java 21 (virtual threads), but the Gradle daemon itself
// only needs to be able to run. Resolve the 21 toolchain automatically so a
// machine with any other JDK can still build the benchmark.
plugins {
    id("org.gradle.toolchains.foojay-resolver-convention") version "0.8.0"
}
