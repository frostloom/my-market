# Fixed official RocketMQ 5.5.1 distribution on the cached ARM64 Java base.
# Build context is the SHA512-verified unpacked release under ignored runtime/;
# no repository secrets, SDK modules, or business sources enter this image.
FROM docker.m.daocloud.io/apache/kafka:3.7.0
USER root
COPY . /opt/rocketmq/
ENV JAVA_HOME=/opt/java/openjdk HOME=/data ROCKETMQ_HOME=/opt/rocketmq
WORKDIR /opt/rocketmq
ENTRYPOINT ["/bin/sh", "/r4/rocketmq-verification-init.sh"]
