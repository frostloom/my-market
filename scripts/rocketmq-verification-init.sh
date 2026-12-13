#!/bin/sh
set -eu
# Only the validated private compose project may invoke these role commands.
[ "${R4_VERIFICATION_OWNER:-}" = task9-020a775-r4-seckill ] || exit 64
[ "${R4_VERIFICATION_PROJECT:-}" = my-market-r4-verify ] || exit 64
CP='/opt/rocketmq/conf:/opt/rocketmq/lib/*'
JAVA="$JAVA_HOME/bin/java"
role="${1:-}"
case "$role" in
 namesrv)
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.namesrv.NamesrvStartup
  ;;
 broker)
  printf '%s\n' 'brokerClusterName=mall-verify-task1' 'brokerName=rmq-broker' 'brokerId=0' 'brokerIP1=rmq-broker' 'brokerIP2=rmq-broker' 'listenPort=10911' 'namesrvAddr=rmq-namesrv:9876' 'autoCreateTopicEnable=false' 'autoCreateSubscriptionGroup=false' 'brokerRole=ASYNC_MASTER' 'flushDiskType=SYNC_FLUSH' 'timerWheelEnable=true' 'timerMaxDelaySec=86400' 'storePathRootDir=/data/store' 'mappedFileSizeCommitLog=67108864' 'diskMaxUsedSpaceRatio=95' > /tmp/broker.conf
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 --add-opens=java.base/java.nio=ALL-UNNAMED --add-opens=java.base/sun.nio.ch=ALL-UNNAMED -cp "$CP" org.apache.rocketmq.broker.BrokerStartup -c /tmp/broker.conf
  ;;
 proxy)
  printf '%s\n' '{"rocketMQClusterName":"mall-verify-task1","heartbeatSyncerTopicClusterName":"mall-verify-task1","heartbeatSyncerTopicName":"mall_verify_task1_heartbeat","proxyClusterName":"mall-verify-task1","proxyName":"rmq-proxy","grpcServerPort":8081,"remotingListenPort":8080,"namesrvAddr":"rmq-namesrv:9876","grpcThreadPoolNums":8,"enableBatchAck":false,"useEndpointPortFromRequest":true}' > /tmp/proxy.json
  exec "$JAVA" -Xms256m -Xmx512m -XX:MaxDirectMemorySize=256m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.proxy.ProxyStartup -n rmq-namesrv:9876 -pc /tmp/proxy.json
  ;;
 init)
  admin() { "$JAVA" -Xms256m -Xmx512m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.tools.command.MQAdminStartup "$@"; }
  # Proxy's system-message syncer needs this topic before it can become healthy;
  # broker auto-creation is intentionally disabled.
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_verify_task1_heartbeat -r 1 -w 1 -a +message.type=NORMAL
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_verify_task1_normal -r 1 -w 1 -a +message.type=NORMAL
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_verify_task1_delay -r 1 -w 1 -a +message.type=DELAY
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g mall_verify_task1_normal
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g mall_verify_task1_delay
  printf '%s\n' 'RMQ_PRIVATE_INIT_EXIT=0'
  ;;
 init-seckill)
  # Task3 owned NORMAL diagnostic resources only. Never clear probe topics.
  admin() { "$JAVA" -Xms256m -Xmx512m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.tools.command.MQAdminStartup "$@"; }
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_seckill_orders_v2 -r 1 -w 1 -a +message.type=NORMAL
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g mall_seckill_persist_v2
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g trade_seckill_order_v1
  # Dedicated dark-verification group; never the production or frozen R4 group.
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g trade_seckill_order_verify_v1
  printf '%s\n' 'RMQ_PRIVATE_SECKILL_INIT_EXIT=0'
  ;;
 init-order)
  # Task4b owned resources only; never purge or clear existing evidence.
  admin() { "$JAVA" -Xms256m -Xmx512m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.tools.command.MQAdminStartup "$@"; }
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_order_work_v1 -r 1 -w 1 -a +message.type=NORMAL
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_order_deadlines_v1 -r 1 -w 1 -a +message.type=DELAY
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_order_events_v1 -r 1 -w 1 -a +message.type=NORMAL
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g mall_order_worker_v1
  if [ -n "${TASK4B_VERIFY_GROUP:-}" ]; then
   printf '%s\n' "$TASK4B_VERIFY_GROUP" | grep -Eq '^mall_order_worker_verify_[0-9a-f]{32}$' || exit 64
   admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g "$TASK4B_VERIFY_GROUP"
  fi
  printf '%s\n' 'RMQ_PRIVATE_ORDER_INIT_EXIT=0'
  ;;
 init-promotion)
  # Task9b1 owned DELAY topic + independent worker group only. No reset, no
  # purge, no offset rewrite: a later Task10 deployment creates the resources and
  # an operator proves readiness with a read-only route query.
  admin() { "$JAVA" -Xms256m -Xmx512m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.tools.command.MQAdminStartup "$@"; }
  admin updateTopic -n rmq-namesrv:9876 -b rmq-broker:10911 -t mall_promotion_deadlines_v1 -r 1 -w 1 -a +message.type=DELAY
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g mall_promotion_worker_v1
  printf '%s\n' 'RMQ_PRIVATE_PROMOTION_INIT_EXIT=0'
  ;;
 init-verify-group)
  # Create AND initialize one brand-new never-used probe group only.
  # No topic/group purge, no reset of any other group, no topic deletion.
  # The launcher must already have proven this exact name absent (no group
  # config, no offset progress, no online client) before this runs.
  group="${TASK4B_VERIFY_GROUP:-}"
  printf '%s\n' "$group" | grep -Eq '^mall_order_worker_verify_[0-9a-f]{32}$' || exit 64
  admin() { "$JAVA" -Xms256m -Xmx512m -XX:ActiveProcessorCount=2 -cp "$CP" org.apache.rocketmq.tools.command.MQAdminStartup "$@"; }
  # Both topics must already exist from the reviewed init-order run; refuse to
  # invent resources silently here.
  for topic in mall_order_work_v1 mall_order_deadlines_v1; do
   admin topicRoute -n rmq-namesrv:9876 -t "$topic" >/dev/null 2>&1 || { printf '%s\n' "RMQ_VERIFY_GROUP_TOPIC_MISSING=$topic"; exit 65; }
  done
  # Re-check absence immediately before creation (public read surfaces only).
  # getConsumerConfig is the only read that distinguishes an existing group from
  # an absent one; consumerProgress prints per-topic rows for any group name.
  if admin getConsumerConfig -n rmq-namesrv:9876 -g "$group" 2>/dev/null | grep -q 'groupName'; then
   printf '%s\n' "RMQ_VERIFY_GROUP_EXISTS=$group"; exit 66
  fi
  if admin consumerProgress -n rmq-namesrv:9876 2>/dev/null | grep -q "^$group"; then
   printf '%s\n' "RMQ_VERIFY_GROUP_PROGRESS=$group"; exit 66
  fi
  if admin consumerConnection -n rmq-namesrv:9876 -g "$group" 2>/dev/null | grep -q 'ConsumerConnection'; then
   printf '%s\n' "RMQ_VERIFY_GROUP_CLIENTS=$group"; exit 66
  fi
  # create only this exact group
  admin updateSubGroup -n rmq-namesrv:9876 -b rmq-broker:10911 -g "$group" || exit 67
  # Initialize both probe topics to one explicit broker-verifiable timestamp,
  # BEFORE any run order/message publishes. Future older DELAY appends may still
  # arrive; durable aggregate-mismatch isolation is what protects the run.
  # One explicit broker-verifiable timestamp in epoch milliseconds, taken from
  # this run BEFORE any order/message is published. Do not rely on GNU-only
  # `date +%s%3N`: this image's date may only support seconds.
  stamp="$(( $(date +%s) * 1000 ))"
  printf '%s\n' "$stamp" | grep -Eq '^[0-9]{13}$' || { printf '%s\n' "RMQ_VERIFY_BAD_TIMESTAMP=$stamp"; exit 68; }
  for topic in mall_order_work_v1 mall_order_deadlines_v1; do
   admin resetOffsetByTime -n rmq-namesrv:9876 -g "$group" -t "$topic" -s "$stamp" 2>&1 | tee /tmp/r4_verify_reset_$topic.log || exit 68
   grep -q '^#brokerName' /tmp/r4_verify_reset_$topic.log || { printf '%s\n' "RMQ_VERIFY_RESET_UNCONFIRMED=$topic"; exit 68; }
  done
  printf 'RMQ_VERIFY_GROUP=%s\n' "$group"
  printf 'RMQ_VERIFY_GROUP_TIMESTAMP_MS=%s\n' "$stamp"
  printf 'RMQ_VERIFY_GROUP_INIT_EXIT=0\n'
  ;;
 *) exit 64 ;;
esac
