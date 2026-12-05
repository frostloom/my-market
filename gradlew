#!/bin/sh
#
# Gradle Wrapper 启动脚本（POSIX sh）。
#
# 与官方 gradlew 同形：定位自身目录、找到 JAVA_HOME 或 java、把
# gradle-wrapper.jar 作为主类执行。所有版本与校验和都在
# gradle/wrapper/gradle-wrapper.properties，本脚本不含版本信息。
#
# 不生成 gradlew.bat：本仓开发与 CI 都在 POSIX 环境（macOS/Linux 容器），
# 多一份未验证的 Windows 脚本只会成为第二处需要同步的入口。

set -e

APP_HOME=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)

# --- 定位 Java -------------------------------------------------------------
if [ -n "${JAVA_HOME:-}" ] && [ -x "$JAVA_HOME/bin/java" ]; then
    JAVACMD="$JAVA_HOME/bin/java"
elif command -v java >/dev/null 2>&1; then
    JAVACMD=$(command -v java)
else
    echo "ERROR: JAVA_HOME is not set and no 'java' command could be found." >&2
    echo "Install a JDK (21 or newer) and set JAVA_HOME." >&2
    exit 1
fi

# --- 组装 JVM 参数 ---------------------------------------------------------
# GRADLE_OPTS 与 JAVA_OPTS 都沿用官方语义；DEFAULT_JVM_OPTS 是本仓默认。
# 变量保持不带引号：下面的 exec 依赖 shell 分词把它们拆成独立参数。
DEFAULT_JVM_OPTS="-Xmx64m -Xms64m"

# shellcheck disable=SC2086
exec "$JAVACMD" \
    $DEFAULT_JVM_OPTS \
    ${JAVA_OPTS:-} \
    ${GRADLE_OPTS:-} \
    "-Dorg.gradle.appname=gradlew" \
    -classpath "$APP_HOME/gradle/wrapper/gradle-wrapper.jar" \
    org.gradle.wrapper.GradleWrapperMain \
    "$@"
