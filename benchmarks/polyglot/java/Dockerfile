# Builds the Java benchmark adapter. It compiles the same contract proto the Go
# adapter uses and runs the same lua/reserve.lua mounted at runtime; nothing
# here depends on product code.
#
# Build context is benchmarks/polyglot (see compose.yml), because the Gradle
# build needs both java/ and the shared contract/ directory.
#
# Debian, not alpine: protoc-gen-grpc-java and protoc ship as glibc-linked
# binaries (ld-linux-aarch64.so.1), so they cannot execute on musl at all.
FROM docker.m.daocloud.io/library/eclipse-temurin:21-jdk AS build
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

FROM docker.m.daocloud.io/library/eclipse-temurin:21-jre
WORKDIR /bench
COPY --from=build /src/java/build/install/java /bench
COPY java/entrypoint.sh /bench/entrypoint.sh
RUN chmod +x /bench/entrypoint.sh
EXPOSE 9090
# JFR is NOT enabled here. Even the default preset measurably lowers
# throughput, and a run that is being timed must not also be profiled — the
# number would describe the profiler, not the adapter. run-suite.py takes the
# profile in a separate, untimed pass with JFR_ENABLE=1.
#
# JAVA_OPTS is used rather than argv because /bench/bin/java is Gradle's
# launcher script and swallows leading -X/-D arguments instead of passing them
# to the JVM.
ENV JFR_ENABLE=0
ENTRYPOINT ["/bench/entrypoint.sh"]
