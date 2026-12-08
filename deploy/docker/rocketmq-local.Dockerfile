# Local development RocketMQ 5.5.1, built from the official binary release.
#
# Why this exists: the `rocketmq` compose profile referenced
# `my-market/rocketmq:5.5.1-local`, but nothing in the repository built or
# documented that tag — `docker compose --profile rocketmq up` failed with
# "pull access denied" on a clean machine, and the Java outbox relay had no
# broker to deliver to.
#
# It is deliberately NOT the frozen R4 verification image. It has its own tag,
# and scripts/rocketmq-local-init.sh refuses to start under the private
# verification project, so this image can never be attached to that stack.
#
# The release is pinned by version and verified by SHA-512: a floating download
# would let two machines build different brokers under the same tag.
#
# The archive is a build context file, not a URL fetched inside the build: a
# download inside RUN makes the layer depend on network reachability at build
# time and cannot be cached by digest. Fetch it once and pass its SHA-512:
#
#   curl -fsSLO https://archive.apache.org/dist/rocketmq/5.5.1/rocketmq-all-5.5.1-bin-release.zip
#   docker build -f deploy/docker/rocketmq-local.Dockerfile \
#     --build-arg ROCKETMQ_ARCHIVE=rocketmq-all-5.5.1-bin-release.zip \
#     -t my-market/rocketmq:5.5.1-local .
ARG JRE_IMAGE=eclipse-temurin:21-jre
ARG ROCKETMQ_VERSION=5.5.1
# SHA-512 of rocketmq-all-5.5.1-bin-release.zip from archive.apache.org,
# computed 2026-12-08.
ARG ROCKETMQ_SHA512=21555d9bd79792ac89f246566f19f58e300784c59b96289fd0c74db14787861081fb60ebb95cf541bf20a3e508bf3b70feb9596ea3ba6dc5dc88fa6081f00577

FROM ${JRE_IMAGE}

ARG ROCKETMQ_VERSION
ARG ROCKETMQ_SHA512
ARG ROCKETMQ_ARCHIVE

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates unzip bash \
    && rm -rf /var/lib/apt/lists/*

COPY ${ROCKETMQ_ARCHIVE} /tmp/rocketmq.zip
RUN echo "${ROCKETMQ_SHA512}  /tmp/rocketmq.zip" | sha512sum -c - \
    && unzip -q /tmp/rocketmq.zip -d /opt \
    && mv "/opt/rocketmq-all-${ROCKETMQ_VERSION}-bin-release" /opt/rocketmq \
    && rm /tmp/rocketmq.zip

ENV ROCKETMQ_HOME=/opt/rocketmq \
    JAVA_HOME=/opt/java/openjdk \
    HOME=/data

# 9876 nameserver, 10911 broker, 8081 gRPC proxy.
EXPOSE 9876 10911 8081
WORKDIR /data
CMD ["sh", "-c", "echo 'set a role: namesrv | broker | proxy | init' >&2; exit 64"]
