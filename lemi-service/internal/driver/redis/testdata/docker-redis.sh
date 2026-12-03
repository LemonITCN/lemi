#!/usr/bin/env bash
# Redis 驱动集成测试用的容器（docs/drivers/redis.md §17）：单机 Redis 6 / 7 / 8、Valkey 8 与加载了 RedisJSON 的
# Redis 7.4（redis-stack-server，测 Redis 7 上的 JSON 文档）（都带口令）、一个容器里三个端口的 3 主集群、一个容器里的主节点 + 哨兵。
#
#   docker-redis.sh up      启动并等到可用，最后打印测试用的环境变量（eval "$(docker-redis.sh up)" 直接导出）
#   docker-redis.sh down    删除全部容器与匿名卷
#
# 镜像默认加 docker.1panel.live 前缀，CI 里设 REDIS_IMAGE_PREFIX=docker.io/ 直接从 Docker Hub 拉。
# 口令来自环境变量 LEMI_TEST_REDIS_PASSWORD，没有时随机生成（不写死在仓库里）。
set -euo pipefail

PREFIX="${REDIS_IMAGE_PREFIX-docker.1panel.live/}"
PW="${LEMI_TEST_REDIS_PASSWORD:-}"
if [ -z "$PW" ]; then
  PW="lemi-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
fi

# 名称 镜像 端口
STANDALONE="lemi-redis-6 library/redis:6 16306
lemi-redis-7 library/redis:7 16307
lemi-redis-8 library/redis:8 16308
lemi-redis-valkey8 valkey/valkey:8 16318
lemi-redis-stack7 redis/redis-stack-server:7.4.0-v3 16317"

wait_ping() {
  local name="$1" port="$2" auth="$3"
  for _ in $(seq 1 60); do
    if docker exec "$name" sh -c "PATH=\$PATH:/opt/redis-stack/bin; command -v redis-cli >/dev/null && redis-cli -p ${port} ${auth} ping || valkey-cli -p ${port} ${auth} ping" 2>/dev/null | grep -q PONG; then
      return 0
    fi
    sleep 1
  done
  echo "容器 ${name} 没有启动起来" >&2
  docker logs "$name" >&2 || true
  return 1
}

cmd="${1:-up}"
case "$cmd" in
down)
  for n in lemi-redis-6 lemi-redis-7 lemi-redis-8 lemi-redis-valkey8 lemi-redis-stack7 lemi-redis-cluster lemi-redis-sentinel; do
    docker rm -f -v "$n" >/dev/null 2>&1 || true
  done
  ;;
up)
  targets=""
  while read -r name image port; do
    [ -z "$name" ] && continue
    docker rm -f -v "$name" >/dev/null 2>&1 || true
    case "$image" in
    valkey/*)
      docker run -d --name "$name" -p "127.0.0.1:${port}:${port}" "${PREFIX}${image}" \
        valkey-server --port "$port" --requirepass "$PW" --save "" --appendonly no >/dev/null ;;
    redis/redis-stack-server:*)
      # 不走镜像自带的启动脚本：直接起 redis-server，只加载 RedisJSON
      docker run -d --name "$name" -p "127.0.0.1:${port}:${port}" --entrypoint /opt/redis-stack/bin/redis-server "${PREFIX}${image}" \
        --port "$port" --requirepass "$PW" --save "" --appendonly no --loadmodule /opt/redis-stack/lib/rejson.so >/dev/null ;;
    *)
      docker run -d --name "$name" -p "127.0.0.1:${port}:${port}" "${PREFIX}${image}" \
        redis-server --port "$port" --requirepass "$PW" --save "" --appendonly no >/dev/null ;;
    esac
    wait_ping "$name" "$port" "-a $PW --no-auth-warning"
    targets="${targets}${targets:+,}${name#lemi-redis-}=127.0.0.1:${port}"
  done <<< "$STANDALONE"

  # 3 主集群：一个容器、三个端口，节点通告 127.0.0.1（宿主机把同样的端口映射进来）
  docker rm -f -v lemi-redis-cluster >/dev/null 2>&1 || true
  docker run -d --name lemi-redis-cluster -p 127.0.0.1:17000-17002:17000-17002 "${PREFIX}library/redis:7" sh -c '
    for p in 17000 17001 17002; do
      redis-server --port $p --cluster-enabled yes --cluster-config-file nodes-$p.conf --save "" --appendonly no --daemonize yes
    done
    sleep 1
    redis-cli --cluster create 127.0.0.1:17000 127.0.0.1:17001 127.0.0.1:17002 --cluster-replicas 0 --cluster-yes
    tail -f /dev/null' >/dev/null
  for _ in $(seq 1 60); do
    if docker exec lemi-redis-cluster redis-cli -p 17000 cluster info 2>/dev/null | grep -q 'cluster_state:ok'; then break; fi
    sleep 1
  done

  # 哨兵：主节点 16390 + 哨兵 26390，哨兵报告的主节点地址是 127.0.0.1:16390
  docker rm -f -v lemi-redis-sentinel >/dev/null 2>&1 || true
  docker run -d --name lemi-redis-sentinel -p 127.0.0.1:16390:16390 -p 127.0.0.1:26390:26390 "${PREFIX}library/redis:7" sh -c '
    redis-server --port 16390 --save "" --appendonly no --daemonize yes
    printf "port 26390\nsentinel monitor mymaster 127.0.0.1 16390 1\nsentinel down-after-milliseconds mymaster 5000\n" > /tmp/sentinel.conf
    exec redis-sentinel /tmp/sentinel.conf' >/dev/null
  wait_ping lemi-redis-sentinel 26390 ""

  echo "export LEMI_TEST_REDIS='${targets}'"
  echo "export LEMI_TEST_REDIS_PASSWORD='${PW}'"
  echo "export LEMI_TEST_REDIS_CLUSTER='127.0.0.1:17000,127.0.0.1:17001,127.0.0.1:17002'"
  echo "export LEMI_TEST_REDIS_SENTINEL='mymaster@127.0.0.1:26390'"
  ;;
*)
  echo "用法：$0 up|down" >&2
  exit 2
  ;;
esac
