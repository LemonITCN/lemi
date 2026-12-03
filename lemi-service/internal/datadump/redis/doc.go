// Package redis 是 Redis 的自研备份、还原与校验（docs/drivers/redis.md §13）：.lemiredis（DUMP + TTL + 类型）、
// 可读的命令文本、DUMP 负载解码与内容哈希，并向备份引擎注册 Kit（方式 lemi、commands）。
package redis
