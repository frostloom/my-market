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
# 服务名是部署形态的一部分：compose 里叫 rmq-namesrv / rmq-broker，K8s 里叫
# rocketmq-namesrv / rocketmq-broker。写死前者会让后者的 broker 注册一个集群里
# 解析不了的地址，proxy 起来时找不到 broker，只报 "create system broadcast
# topic failed"——错误消息里没有地址，看不出是命名问题。因此由环境变量给，
# 默认保持 compose 的名字。
NAMESRV="${ROCKETMQ_NAMESRV:-rmq-namesrv:9876}"
BROKER="${ROCKETMQ_BROKER:-rmq-broker:10911}"
BROKER_IP="${ROCKETMQ_BROKER_IP:-rmq-broker}"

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
   "brokerIP1=$BROKER_IP" \
   "brokerIP2=$BROKER_IP" \
   'listenPort=10911' \
   "namesrvAddr=$NAMESRV" \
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
  printf '%s\n' "{\"rocketMQClusterName\":\"$CLUSTER\",\"heartbeatSyncerTopicClusterName\":\"$CLUSTER\",\"heartbeatSyncerTopicName\":\"mall_local_dev_heartbeat\",\"proxyClusterName\":\"$CLUSTER\",\"proxyName\":\"rmq-proxy\",\"grpcServerPort\":8081,\"remotingListenPort\":8080,\"namesrvAddr\":\"$NAMESRV\",\"grpcThreadPoolNums\":8,\"enableBatchAck\":false,\"useEndpointPortFromRequest\":true}" > /tmp/proxy.json
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.proxy.ProxyStartup -n "$NAMESRV" -pc /tmp/proxy.json
  ;;
 init)
  # Trade's own task topic and its worker group. Both are this repository's
  # names; neither is a frozen R4 name. Broker startup can race the init job,
  # and mqadmin exits 0 even after a failed update, so retry until the command
  # reports success or fail the job explicitly.
  attempt=0
  topic_done=0
  while [ "$attempt" -lt 60 ]; do
    attempt=$((attempt + 1))
    out=$(admin updateTopic -n "$NAMESRV" -b "$BROKER" -t commerce_trade_tasks_v1 -r 1 -w 1 -a +message.type=NORMAL 2>&1 || true)
    case "$out" in
      *"create topic to"*) topic_done=1; break ;;
    esac
    sleep 2
  done
  if [ "$topic_done" -ne 1 ]; then
    printf '%s\n' "rocketmq topic init failed after $attempt attempts" "$out" >&2
    exit 1
  fi
  attempt=0
  group_done=0
  while [ "$attempt" -lt 60 ]; do
    attempt=$((attempt + 1))
    out=$(admin updateSubGroup -n "$NAMESRV" -b "$BROKER" -g trade_fulfillment_worker_v1 2>&1 || true)
    case "$out" in
      *"create subscription group to"*) group_done=1; break ;;
    esac
    sleep 2
  done
  if [ "$group_done" -ne 1 ]; then
    printf '%s\n' "rocketmq group init failed after $attempt attempts" "$out" >&2
    exit 1
  fi
  printf '%s\n' 'RMQ_LOCAL_INIT_EXIT=0'
  ;;
 *)
  printf '%s\n' "unknown role: $role" >&2
  exit 64
  ;;
esac
