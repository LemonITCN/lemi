package lang

import (
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Redis 命令表：命令名（两词命令写全）| 参数语法 | 键参数位置（first:last:step，last 为负数表示从末尾数，空表示没有键）。
const redisCommandTable = `
GET|key|1
SET|key value [NX|XX] [GET] [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|KEEPTTL]|1
SETNX|key value|1
SETEX|key seconds value|1
PSETEX|key milliseconds value|1
MGET|key [key ...]|1:-1
MSET|key value [key value ...]|1:-1:2
MSETNX|key value [key value ...]|1:-1:2
GETSET|key value|1
GETDEL|key|1
GETEX|key [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|PERSIST]|1
GETRANGE|key start end|1
SETRANGE|key offset value|1
APPEND|key value|1
STRLEN|key|1
INCR|key|1
INCRBY|key increment|1
INCRBYFLOAT|key increment|1
DECR|key|1
DECRBY|key decrement|1
LCS|key1 key2 [LEN] [IDX] [MINMATCHLEN min-match-len] [WITHMATCHLEN]|1:2
DEL|key [key ...]|1:-1
UNLINK|key [key ...]|1:-1
EXISTS|key [key ...]|1:-1
EXPIRE|key seconds [NX|XX|GT|LT]|1
PEXPIRE|key milliseconds [NX|XX|GT|LT]|1
EXPIREAT|key unix-time-seconds [NX|XX|GT|LT]|1
PEXPIREAT|key unix-time-milliseconds [NX|XX|GT|LT]|1
EXPIRETIME|key|1
PEXPIRETIME|key|1
TTL|key|1
PTTL|key|1
PERSIST|key|1
TYPE|key|1
RENAME|key newkey|1:2
RENAMENX|key newkey|1:2
KEYS|pattern|
SCAN|cursor [MATCH pattern] [COUNT count] [TYPE type]|
RANDOMKEY||
DUMP|key|1
RESTORE|key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]|1
TOUCH|key [key ...]|1:-1
COPY|source destination [DB destination-db] [REPLACE]|1:2
MOVE|key db|1
SORT|key [BY pattern] [LIMIT offset count] [GET pattern ...] [ASC|DESC] [ALPHA] [STORE destination]|1
SORT_RO|key [BY pattern] [LIMIT offset count] [GET pattern ...] [ASC|DESC] [ALPHA]|1
OBJECT ENCODING|key|2
OBJECT FREQ|key|2
OBJECT IDLETIME|key|2
OBJECT REFCOUNT|key|2
MEMORY USAGE|key [SAMPLES count]|2
MEMORY STATS||
MEMORY DOCTOR||
WAIT|numreplicas timeout|
HSET|key field value [field value ...]|1
HSETNX|key field value|1
HGET|key field|1
HMGET|key field [field ...]|1
HMSET|key field value [field value ...]|1
HGETALL|key|1
HDEL|key field [field ...]|1
HEXISTS|key field|1
HKEYS|key|1
HVALS|key|1
HLEN|key|1
HINCRBY|key field increment|1
HINCRBYFLOAT|key field increment|1
HSCAN|key cursor [MATCH pattern] [COUNT count] [NOVALUES]|1
HSTRLEN|key field|1
HRANDFIELD|key [count [WITHVALUES]]|1
HEXPIRE|key seconds [NX|XX|GT|LT] FIELDS numfields field [field ...]|1
HTTL|key FIELDS numfields field [field ...]|1
HPERSIST|key FIELDS numfields field [field ...]|1
LPUSH|key element [element ...]|1
RPUSH|key element [element ...]|1
LPUSHX|key element [element ...]|1
RPUSHX|key element [element ...]|1
LPOP|key [count]|1
RPOP|key [count]|1
LLEN|key|1
LRANGE|key start stop|1
LINDEX|key index|1
LSET|key index element|1
LINSERT|key BEFORE|AFTER pivot element|1
LREM|key count element|1
LTRIM|key start stop|1
LPOS|key element [RANK rank] [COUNT num-matches] [MAXLEN len]|1
LMOVE|source destination LEFT|RIGHT LEFT|RIGHT|1:2
BLMOVE|source destination LEFT|RIGHT LEFT|RIGHT timeout|1:2
BLPOP|key [key ...] timeout|1:-2
BRPOP|key [key ...] timeout|1:-2
RPOPLPUSH|source destination|1:2
LMPOP|numkeys key [key ...] LEFT|RIGHT [COUNT count]|
SADD|key member [member ...]|1
SREM|key member [member ...]|1
SMEMBERS|key|1
SISMEMBER|key member|1
SMISMEMBER|key member [member ...]|1
SCARD|key|1
SPOP|key [count]|1
SRANDMEMBER|key [count]|1
SINTER|key [key ...]|1:-1
SINTERCARD|numkeys key [key ...] [LIMIT limit]|
SUNION|key [key ...]|1:-1
SDIFF|key [key ...]|1:-1
SINTERSTORE|destination key [key ...]|1:-1
SUNIONSTORE|destination key [key ...]|1:-1
SDIFFSTORE|destination key [key ...]|1:-1
SMOVE|source destination member|1:2
SSCAN|key cursor [MATCH pattern] [COUNT count]|1
ZADD|key [NX|XX] [GT|LT] [CH] [INCR] score member [score member ...]|1
ZREM|key member [member ...]|1
ZRANGE|key start stop [BYSCORE|BYLEX] [REV] [LIMIT offset count] [WITHSCORES]|1
ZRANGEBYSCORE|key min max [WITHSCORES] [LIMIT offset count]|1
ZREVRANGE|key start stop [WITHSCORES]|1
ZREVRANGEBYSCORE|key max min [WITHSCORES] [LIMIT offset count]|1
ZRANGEBYLEX|key min max [LIMIT offset count]|1
ZRANK|key member [WITHSCORE]|1
ZREVRANK|key member [WITHSCORE]|1
ZSCORE|key member|1
ZMSCORE|key member [member ...]|1
ZCARD|key|1
ZCOUNT|key min max|1
ZLEXCOUNT|key min max|1
ZINCRBY|key increment member|1
ZPOPMIN|key [count]|1
ZPOPMAX|key [count]|1
BZPOPMIN|key [key ...] timeout|1:-2
BZPOPMAX|key [key ...] timeout|1:-2
ZREMRANGEBYRANK|key start stop|1
ZREMRANGEBYSCORE|key min max|1
ZREMRANGEBYLEX|key min max|1
ZUNIONSTORE|destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX]|1
ZINTERSTORE|destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX]|1
ZUNION|numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX] [WITHSCORES]|
ZINTER|numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX] [WITHSCORES]|
ZDIFF|numkeys key [key ...] [WITHSCORES]|
ZDIFFSTORE|destination numkeys key [key ...]|1
ZRANDMEMBER|key [count [WITHSCORES]]|1
ZSCAN|key cursor [MATCH pattern] [COUNT count]|1
ZRANGESTORE|dst src min max [BYSCORE|BYLEX] [REV] [LIMIT offset count]|1:2
ZMPOP|numkeys key [key ...] MIN|MAX [COUNT count]|
XADD|key [NOMKSTREAM] [MAXLEN|MINID [=|~] threshold [LIMIT count]] *|id field value [field value ...]|1
XRANGE|key start end [COUNT count]|1
XREVRANGE|key end start [COUNT count]|1
XLEN|key|1
XDEL|key id [id ...]|1
XTRIM|key MAXLEN|MINID [=|~] threshold [LIMIT count]|1
XREAD|[COUNT count] [BLOCK milliseconds] STREAMS key [key ...] id [id ...]|
XREADGROUP|GROUP group consumer [COUNT count] [BLOCK milliseconds] [NOACK] STREAMS key [key ...] id [id ...]|
XACK|key group id [id ...]|1
XPENDING|key group [[IDLE min-idle-time] start end count [consumer]]|1
XCLAIM|key group consumer min-idle-time id [id ...] [IDLE ms] [TIME unix-time-milliseconds] [RETRYCOUNT count] [FORCE] [JUSTID]|1
XAUTOCLAIM|key group consumer min-idle-time start [COUNT count] [JUSTID]|1
XGROUP CREATE|key group id|$ [MKSTREAM] [ENTRIESREAD entries-read]|2
XGROUP DESTROY|key group|2
XGROUP SETID|key group id|$|2
XGROUP CREATECONSUMER|key group consumer|2
XGROUP DELCONSUMER|key group consumer|2
XINFO STREAM|key [FULL [COUNT count]]|2
XINFO GROUPS|key|2
XINFO CONSUMERS|key group|2
SETBIT|key offset value|1
GETBIT|key offset|1
BITCOUNT|key [start end [BYTE|BIT]]|1
BITPOS|key bit [start [end [BYTE|BIT]]]|1
BITOP|AND|OR|XOR|NOT destkey key [key ...]|2:-1
BITFIELD|key [GET encoding offset] [SET encoding offset value] [INCRBY encoding offset increment] [OVERFLOW WRAP|SAT|FAIL]|1
PFADD|key [element [element ...]]|1
PFCOUNT|key [key ...]|1:-1
PFMERGE|destkey [sourcekey [sourcekey ...]]|1:-1
GEOADD|key [NX|XX] [CH] longitude latitude member [longitude latitude member ...]|1
GEODIST|key member1 member2 [M|KM|FT|MI]|1
GEOHASH|key [member [member ...]]|1
GEOPOS|key [member [member ...]]|1
GEOSEARCH|key FROMMEMBER member|FROMLONLAT longitude latitude BYRADIUS radius M|KM|FT|MI|BYBOX width height M|KM|FT|MI [ASC|DESC] [COUNT count [ANY]] [WITHCOORD] [WITHDIST] [WITHHASH]|1
GEOSEARCHSTORE|destination source FROMMEMBER member|FROMLONLAT longitude latitude BYRADIUS radius M|KM|FT|MI|BYBOX width height M|KM|FT|MI [ASC|DESC] [COUNT count [ANY]] [STOREDIST]|1:2
GEORADIUS|key longitude latitude radius M|KM|FT|MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC|DESC]|1
GEORADIUSBYMEMBER|key member radius M|KM|FT|MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC|DESC]|1
PUBLISH|channel message|
SPUBLISH|shardchannel message|
SUBSCRIBE|channel [channel ...]|
PSUBSCRIBE|pattern [pattern ...]|
UNSUBSCRIBE|[channel [channel ...]]|
PUNSUBSCRIBE|[pattern [pattern ...]]|
PUBSUB CHANNELS|[pattern]|
PUBSUB NUMSUB|[channel [channel ...]]|
PUBSUB NUMPAT||
MULTI||
EXEC||
DISCARD||
WATCH|key [key ...]|1:-1
UNWATCH||
EVAL|script numkeys [key [key ...]] [arg [arg ...]]|
EVALSHA|sha1 numkeys [key [key ...]] [arg [arg ...]]|
EVAL_RO|script numkeys [key [key ...]] [arg [arg ...]]|
SCRIPT LOAD|script|
SCRIPT EXISTS|sha1 [sha1 ...]|
SCRIPT FLUSH|[ASYNC|SYNC]|
SCRIPT KILL||
FCALL|function numkeys [key [key ...]] [arg [arg ...]]|
FCALL_RO|function numkeys [key [key ...]] [arg [arg ...]]|
FUNCTION LIST|[LIBRARYNAME library-name-pattern] [WITHCODE]|
FUNCTION LOAD|[REPLACE] function-code|
FUNCTION DELETE|library-name|
FUNCTION FLUSH|[ASYNC|SYNC]|
PING|[message]|
ECHO|message|
INFO|[section [section ...]]|
DBSIZE||
SELECT|index|
SWAPDB|index1 index2|
FLUSHDB|[ASYNC|SYNC]|
FLUSHALL|[ASYNC|SYNC]|
TIME||
LASTSAVE||
SAVE||
BGSAVE|[SCHEDULE]|
BGREWRITEAOF||
CONFIG GET|parameter [parameter ...]|
CONFIG SET|parameter value [parameter value ...]|
CONFIG RESETSTAT||
CONFIG REWRITE||
CLIENT LIST|[TYPE NORMAL|MASTER|REPLICA|PUBSUB] [ID client-id [client-id ...]]|
CLIENT KILL|[ID client-id] [TYPE NORMAL|MASTER|SLAVE|REPLICA|PUBSUB] [USER username] [ADDR ip:port] [LADDR ip:port] [SKIPME YES|NO]|
CLIENT SETNAME|connection-name|
CLIENT GETNAME||
CLIENT ID||
CLIENT INFO||
CLIENT PAUSE|timeout [WRITE|ALL]|
CLIENT UNPAUSE||
CLIENT NO-EVICT|ON|OFF|
CLIENT TRACKING|ON|OFF [REDIRECT client-id] [PREFIX prefix [PREFIX prefix ...]] [BCAST] [OPTIN] [OPTOUT] [NOLOOP]|
SLOWLOG GET|[count]|
SLOWLOG LEN||
SLOWLOG RESET||
LATENCY LATEST||
LATENCY HISTORY|event|
LATENCY RESET|[event [event ...]]|
LATENCY DOCTOR||
COMMAND COUNT||
COMMAND INFO|[command-name [command-name ...]]|
COMMAND DOCS|[command-name [command-name ...]]|
COMMAND LIST|[FILTERBY MODULE module-name|ACLCAT category|PATTERN pattern]|
COMMAND GETKEYS|command [arg [arg ...]]|
ACL LIST||
ACL USERS||
ACL WHOAMI||
ACL GETUSER|username|
ACL SETUSER|username [rule [rule ...]]|
ACL DELUSER|username [username ...]|
ACL CAT|[category]|
ACL LOG|[count|RESET]|
MONITOR||
DEBUG OBJECT|key|2
SHUTDOWN|[NOSAVE|SAVE] [NOW] [FORCE] [ABORT]|
REPLICAOF|host port|NO ONE|
SLAVEOF|host port|NO ONE|
ROLE||
CLUSTER INFO||
CLUSTER NODES||
CLUSTER SLOTS||
CLUSTER SHARDS||
CLUSTER KEYSLOT|key|
CLUSTER COUNTKEYSINSLOT|slot|
CLUSTER GETKEYSINSLOT|slot count|
MODULE LIST||
AUTH|[username] password|
HELLO|[protover [AUTH username password] [SETNAME clientname]]|
QUIT||
RESET||
MIGRATE|host port key|"" destination-db timeout [COPY] [REPLACE] [AUTH password] [KEYS key [key ...]]|
JSON.GET|key [INDENT indent] [NEWLINE newline] [SPACE space] [path [path ...]]|1
JSON.SET|key path value [NX|XX]|1
JSON.DEL|key [path]|1
JSON.TYPE|key [path]|1
JSON.MGET|key [key ...] path|1:-2
JSON.ARRAPPEND|key path value [value ...]|1
JSON.ARRLEN|key [path]|1
JSON.NUMINCRBY|key path value|1
JSON.OBJKEYS|key [path]|1
JSON.STRLEN|key [path]|1
`

// redisContainers 是两词命令的第一个词。
var redisContainers = map[string]bool{"OBJECT": true, "MEMORY": true, "XGROUP": true, "XINFO": true, "PUBSUB": true,
	"SCRIPT": true, "FUNCTION": true, "CONFIG": true, "CLIENT": true, "SLOWLOG": true, "LATENCY": true, "COMMAND": true,
	"ACL": true, "DEBUG": true, "CLUSTER": true, "MODULE": true}

type redisCmd struct {
	name    string // 大写，两词命令带空格
	args    string
	first   int // 第一个键参数的位置（命令名之后从 1 数；两词命令的子命令算第 1 个）
	last    int // 负数从末尾数
	step    int
	options map[string]bool // 语法里的大写选项词
}

var (
	redisOnce sync.Once
	redisCmds map[string]*redisCmd
	redisList []*redisCmd
)

func redisTable() map[string]*redisCmd {
	redisOnce.Do(func() {
		redisCmds = map[string]*redisCmd{}
		for _, line := range strings.Split(redisCommandTable, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.Split(line, "|")
			// 参数语法本身可能含 |：第一段是名字，最后一段是键位置，中间合起来是语法
			name := parts[0]
			keyspec := parts[len(parts)-1]
			args := strings.Join(parts[1:len(parts)-1], "|")
			c := &redisCmd{name: name, args: args, options: map[string]bool{}}
			if keyspec != "" {
				f := strings.Split(keyspec, ":")
				c.first, _ = strconv.Atoi(f[0])
				c.last = c.first
				c.step = 1
				if len(f) > 1 {
					c.last, _ = strconv.Atoi(f[1])
				}
				if len(f) > 2 {
					c.step, _ = strconv.Atoi(f[2])
				}
			}
			for _, w := range strings.FieldsFunc(args, func(r rune) bool { return r == ' ' || r == '[' || r == ']' || r == '|' }) {
				if w == strings.ToUpper(w) && len(w) > 1 && isLetter(w[0]) {
					c.options[w] = true
				}
			}
			redisCmds[name] = c
			redisList = append(redisList, c)
		}
		sort.Slice(redisList, func(i, j int) bool { return redisList[i].name < redisList[j].name })
	})
	return redisCmds
}

// isKeyArg 判断第 i 个参数（命令名之后从 1 数，共 n 个参数）是不是键。
func (c *redisCmd) isKeyArg(i, n int) bool {
	if c.first <= 0 {
		return false
	}
	last := c.last
	if last < 0 {
		last = n + 1 + last
		if last < c.first {
			last = c.first
		}
	}
	if i < c.first || i > last {
		return false
	}
	return (i-c.first)%max(c.step, 1) == 0
}

// redisParams 把参数语法按顶层拆成参数（[…] 整体算一个）。
func redisParams(args string) []string {
	var out []string
	depth := 0
	cur := ""
	for _, r := range args {
		switch {
		case r == '[':
			depth++
			cur += string(r)
		case r == ']':
			depth--
			cur += string(r)
		case r == ' ' && depth == 0:
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
		default:
			cur += string(r)
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
