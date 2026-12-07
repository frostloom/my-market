#!/bin/sh
set -eu
# Local development broker for the commerce profile.
#
# This is NOT the frozen R4 verification broker. It has its own cluster name,
# its own data volumes and its own topic/group init, and it refuses to run
# under the private verification project so a stray `docker compose up` can
# never attach to that project's broker.
#
# It only creates resources this repository's Java services own. It never
# purges a topic, resets an offset, or deletes a group: a local broker that
# wiped state would make every retry test meaningless.
[ "${R4_VERIFICATION_PROJECT:-}" != "my-market-r4-verify" ] || exit 64

CP='/opt/rocketmq/conf:/opt/rocketmq/lib/*'
JAVA="$JAVA_HOME/bin/java"
CLUSTER='mall-local-dev'
role="${1:-}"

admin() { "$JAVA" -Xms256m -Xmx512m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.tools.command.MQAdminStartup "$@"; }

case "$role" in
 namesrv)
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.namesrv.NamesrvStartup
  ;;
 broker)
  printf '%s\n' \
   "brokerClusterName=$CLUSTER" \
   'brokerName=rmq-broker' \
   'brokerId=0' \
   'brokerIP1=rmq-broker' \
   'brokerIP2=rmq-broker' \
   'listenPort=10911' \
   'namesrvAddr=rmq-namesrv:9876' \
   'autoCreateTopicEnable=false' \
   'autoCreateSubscriptionGroup=false' \
   'brokerRole=ASYNC_MASTER' \
   'flushDiskType=SYNC_FLUSH' \
   'timerWheelEnable=true' \
   'timerMaxDelaySec=86400' \
   'storePathRootDir=/data/store' \
   'mappedFileSizeCommitLog=67108864' > /tmp/broker.conf
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 --add-opens=java.base/java.nio=ALL-UNNAMED --add-opens=java.base/sun.nio.ch=ALL-UNNAMED -cp "$CP" org.apache.rocketmq.broker.BrokerStartup -c /tmp/broker.conf
  ;;
 proxy)
  printf '%s\n' "{\"rocketMQClusterName\":\"$CLUSTER\",\"heartbeatSyncerTopicClusterName\":\"$CLUSTER\",\"heartbeatSyncerTopicName\":\"mall_local_dev_heartbeat\",\"proxyClusterName\":\"$CLUSTER\",\"proxyName\":\"rmq-proxy\",\"grpcServerPort\":8081,\"remotingListenPort\":8080,\"namesrvAddr\":\"rmq-namesrv:9876\",\"grpcThreadPoolNums\":8,\"enableBatchAck\":false,\"useEndpointPortFromRequest\":true}" > /tmp/proxy.json
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.proxy.ProxyStartup -n rmq-namesrv:9876 -pc /tmp/proxy.json
  ;;
 init)
  # Trade's own task topic and its worker group. Both are this repository's
  # names; neither is a frozen R4 name.
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t commerce_trade_tasks_v1 -r 1 -w 1 -a +message.type=NORMAL
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g trade_fulfillment_worker_v1
  printf '%s\n' 'RMQ_LOCAL_INIT_EXIT=0'
  ;;
 *)
  printf '%s\n' "unknown role: $role" >&2
  exit 64
  ;;
esac
