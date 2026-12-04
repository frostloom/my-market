// Builds the Java benchmark adapter. It compiles the same contract proto the Go
// adapter uses and runs the same lua/reserve.lua mounted at runtime; nothing
// here depends on product code.
FROM docker.m.daocloud.io/library/eclipse-temurin:21-jdk-alpine AS build
WORKDIR /src

# Copy only what the build needs, so a source edit does not re-download Gradle.
COPY gradlew settings.gradle.kts build.gradle.kts ./
COPY gradle ./gradle
COPY java/build.gradle.kts ./java/build.gradle.kts
COPY contract ./contract
COPY java/src ./java/src

# The Gradle daemon is not needed in an image build and would only add memory
# pressure under the benchmark's cgroup limits.
ENV GRADLE_OPTS="-Dorg.gradle.daemon=false -Dorg.gradle.jvmargs=-Xmx512m"
RUN ./gradlew --no-daemon :java:installDist

FROM docker.m.daocloud.io/library/eclipse-temurin:21-jre-alpine
WORKDIR /bench
COPY --from=build /src/java/build/install/java /bench
EXPOSE 9090
ENTRYPOINT ["/bench/bin/java"]
