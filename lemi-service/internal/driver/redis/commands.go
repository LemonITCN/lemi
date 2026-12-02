package redis

import (
	"sort"
	"strings"
)

// 命令表（docs/drivers/redis.md §6.3、§6.4）：分类、只读判断、键位置、危险 / 必须确认 / 一律禁止、控制台补全与参数提示。
// 前端 lemi-console/src/drivers/redis/commands.ts 由这里生成（commands_gen_test.go），两边必须一致。

// 命令类别（与 sqlclass.Kind 对应）。
const (
	kRead    = "read"
	kDML     = "dml"
	kDDL     = "ddl"
	kAdmin   = "admin"
	kTx      = "tx"
	kSession = "session"
)

// 危险程度。
const (
	dDangerous = "dangerous" // 醒目提示
	dConfirm   = "confirm"   // 任何 AI 档位都要逐条确认（同时醒目提示）
	dForbidden = "forbidden" // Lemi 一律不执行
)

// 分组。
const (
	gString     = "string"
	gBitmap     = "bitmap"
	gHLL        = "hyperloglog"
	gHash       = "hash"
	gList       = "list"
	gSet        = "set"
	gZSet       = "zset"
	gStream     = "stream"
	gGeneric    = "generic"
	gGeo        = "geo"
	gPubSub     = "pubsub"
	gTx         = "transactions"
	gScript     = "scripting"
	gConn       = "connection"
	gServer     = "server"
	gCluster    = "cluster"
	gJSON       = "json"
	gSearch     = "search"
	gTimeSeries = "timeseries"
	gBloom      = "bloom"
	gVector     = "vectorset"
)

// keySpec 描述命令参数里哪些是键（argv[0] 是命令名；带子命令的命令 argv[1] 是子命令）。
type keySpec struct {
	first, last, step int // 键的下标区间（last 为负数表示从末尾数，-1 是最后一个参数）；first = 0 表示没有这种键
	num               int // > 0：argv[num] 是 numkeys，其后 numkeys 个参数是键（first 另给出 numkeys 之前的键，例如目标键）
	// special 需要看参数才能确定的规则：xread（STREAMS 之后的一半）、sort（STORE 目标；BY / GET 模式让引用不完整）、
	// georadius（STORE / STOREDIST 目标）、copy（DB 选项）、move（目标库）、incomplete（会涉及任意键，引用无法完整解析）
	special string
}

// Command 是命令表的一项。
type Command struct {
	Name      string // 大写；带子命令的写成 "CONFIG GET"
	Args      string // 参数写法（不含命令名）
	Group     string
	Kind      string // read | dml | ddl | admin | tx | session
	Danger    string // "" | dangerous | confirm | forbidden
	Reason    string // 危险、确认或禁止的原因（给用户看）
	Summary   string
	SummaryEN string
	Blocking  bool // 可能长时间阻塞（受会话超时约束，可以取消）
	keys      keySpec
}

func (c Command) danger(level, reason string) Command {
	c.Danger, c.Reason = level, reason
	return c
}

func (c Command) blocking() Command {
	c.Blocking = true
	return c
}

func c(name, args, group, kind string, ks keySpec, zh, en string) Command {
	return Command{Name: name, Args: args, Group: group, Kind: kind, keys: ks, Summary: zh, SummaryEN: en}
}

var (
	kNone       = keySpec{}
	k1          = keySpec{first: 1, last: 1, step: 1}
	k12         = keySpec{first: 1, last: 2, step: 1}
	kAll        = keySpec{first: 1, last: -1, step: 1}
	kAllButLast = keySpec{first: 1, last: -2, step: 1}
	kSub        = keySpec{first: 2, last: 2, step: 1} // 子命令后面的第一个参数是键
	kIncomplete = keySpec{special: "incomplete"}
)

func kRange(first, last, step int) keySpec { return keySpec{first: first, last: last, step: step} }
func kNum(pos int) keySpec                 { return keySpec{num: pos} }
func kDestNum(pos int) keySpec             { return keySpec{first: 1, last: 1, step: 1, num: pos} }
func kSpecial(s string) keySpec            { return keySpec{special: s} }

// 常用原因。
const (
	reasonScript    = "执行任意脚本，可绕过只读与库表白名单"
	reasonSubscribe = "进入订阅或监视模式后连接不再返回普通结果，控制台不执行；查看实时命令请用监控页"
	reasonReplicate = "会改变复制关系，可能清空本机数据"
	reasonTopology  = "集群拓扑变更请在服务器上用 redis-cli 操作"
	reasonProtocol  = "会改变会话的认证或协议状态；账号与口令请在连接设置里填写"
	reasonInternal  = "复制与集群内部使用的命令"
)

var commandList = []Command{
	// ---------- string ----------
	c("APPEND", "key value", gString, kDML, k1, "在字符串末尾追加", "Append a value to a string"),
	c("DECR", "key", gString, kDML, k1, "整数值减一", "Decrement an integer by one"),
	c("DECRBY", "key decrement", gString, kDML, k1, "整数值减去指定的数", "Decrement an integer by a number"),
	c("GET", "key", gString, kRead, k1, "取字符串的值", "Get the value of a key"),
	c("GETDEL", "key", gString, kDML, k1, "取值后删除键", "Get the value and delete the key"),
	c("GETEX", "key [EX seconds | PX milliseconds | EXAT unix-time-seconds | PXAT unix-time-milliseconds | PERSIST]", gString, kDML, k1, "取值并设置过期时间", "Get the value and set its expiration"),
	c("GETRANGE", "key start end", gString, kRead, k1, "取字符串的一段", "Get a substring of the value"),
	c("GETSET", "key value", gString, kDML, k1, "设置新值并返回旧值（旧命令）", "Set a new value and return the old one (deprecated)"),
	c("INCR", "key", gString, kDML, k1, "整数值加一", "Increment an integer by one"),
	c("INCRBY", "key increment", gString, kDML, k1, "整数值加上指定的数", "Increment an integer by a number"),
	c("INCRBYFLOAT", "key increment", gString, kDML, k1, "浮点值加上指定的数", "Increment a float by a number"),
	c("LCS", "key1 key2 [LEN] [IDX] [MINMATCHLEN min-match-len] [WITHMATCHLEN]", gString, kRead, k12, "两个字符串的最长公共子序列", "Longest common subsequence of two strings"),
	c("MGET", "key [key ...]", gString, kRead, kAll, "取多个键的值", "Get the values of several keys"),
	c("MSET", "key value [key value ...]", gString, kDML, kRange(1, -1, 2), "设置多个键", "Set several keys"),
	c("MSETNX", "key value [key value ...]", gString, kDML, kRange(1, -1, 2), "这些键都不存在时设置", "Set several keys only if none exists"),
	c("PSETEX", "key milliseconds value", gString, kDML, k1, "设置值与过期毫秒数（旧命令）", "Set the value and a TTL in milliseconds (deprecated)"),
	c("SET", "key value [NX | XX] [GET] [EX seconds | PX milliseconds | EXAT unix-time-seconds | PXAT unix-time-milliseconds | KEEPTTL]", gString, kDML, k1, "设置字符串的值", "Set the string value of a key"),
	c("SETEX", "key seconds value", gString, kDML, k1, "设置值与过期秒数（旧命令）", "Set the value and a TTL in seconds (deprecated)"),
	c("SETNX", "key value", gString, kDML, k1, "键不存在时设置（旧命令）", "Set the value only if the key does not exist (deprecated)"),
	c("SETRANGE", "key offset value", gString, kDML, k1, "覆盖字符串的一段", "Overwrite part of a string"),
	c("STRLEN", "key", gString, kRead, k1, "字符串的字节数", "Length of the string value"),
	c("SUBSTR", "key start end", gString, kRead, k1, "取字符串的一段（旧命令）", "Get a substring (deprecated)"),

	// ---------- bitmap ----------
	c("BITCOUNT", "key [start end [BYTE | BIT]]", gBitmap, kRead, k1, "统计为 1 的位数", "Count the set bits"),
	c("BITFIELD", "key [GET encoding offset | [OVERFLOW WRAP | SAT | FAIL] SET encoding offset value | INCRBY encoding offset increment ...]", gBitmap, kDML, k1, "按位域读写整数", "Arbitrary bitfield integer operations"),
	c("BITFIELD_RO", "key [GET encoding offset ...]", gBitmap, kRead, k1, "只读的位域读取", "Read-only bitfield GET"),
	c("BITOP", "AND | OR | XOR | NOT | DIFF | DIFF1 | ANDOR | ONE destkey key [key ...]", gBitmap, kDML, kRange(2, -1, 1), "位运算并保存结果", "Bitwise operation between strings"),
	c("BITPOS", "key bit [start [end [BYTE | BIT]]]", gBitmap, kRead, k1, "第一个为 0 或 1 的位", "Find the first set or clear bit"),
	c("GETBIT", "key offset", gBitmap, kRead, k1, "取一位", "Get a bit"),
	c("SETBIT", "key offset value", gBitmap, kDML, k1, "设置一位", "Set a bit"),

	// ---------- hyperloglog ----------
	c("PFADD", "key [element ...]", gHLL, kDML, k1, "向 HyperLogLog 添加元素", "Add elements to a HyperLogLog"),
	c("PFCOUNT", "key [key ...]", gHLL, kRead, kAll, "估算基数", "Approximate cardinality"),
	c("PFMERGE", "destkey [sourcekey ...]", gHLL, kDML, kAll, "合并 HyperLogLog", "Merge HyperLogLogs"),

	// ---------- hash ----------
	c("HDEL", "key field [field ...]", gHash, kDML, k1, "删除字段", "Delete fields"),
	c("HEXISTS", "key field", gHash, kRead, k1, "字段是否存在", "Whether a field exists"),
	c("HEXPIRE", "key seconds [NX | XX | GT | LT] FIELDS numfields field [field ...]", gHash, kDML, k1, "设置字段的过期秒数", "Set field TTLs in seconds"),
	c("HEXPIREAT", "key unix-time-seconds [NX | XX | GT | LT] FIELDS numfields field [field ...]", gHash, kDML, k1, "设置字段的过期时刻", "Set field expiration times"),
	c("HEXPIRETIME", "key FIELDS numfields field [field ...]", gHash, kRead, k1, "字段的过期时刻", "Field expiration times"),
	c("HGET", "key field", gHash, kRead, k1, "取字段的值", "Get a field value"),
	c("HGETALL", "key", gHash, kRead, k1, "取全部字段与值", "Get all fields and values"),
	c("HGETDEL", "key FIELDS numfields field [field ...]", gHash, kDML, k1, "取字段的值并删除字段", "Get and delete fields"),
	c("HGETEX", "key [EX seconds | PX milliseconds | EXAT unix-time-seconds | PXAT unix-time-milliseconds | PERSIST] FIELDS numfields field [field ...]", gHash, kDML, k1, "取字段的值并设置过期时间", "Get fields and set their expiration"),
	c("HINCRBY", "key field increment", gHash, kDML, k1, "字段的整数值加上指定的数", "Increment a field integer"),
	c("HINCRBYFLOAT", "key field increment", gHash, kDML, k1, "字段的浮点值加上指定的数", "Increment a field float"),
	c("HKEYS", "key", gHash, kRead, k1, "全部字段名", "All field names"),
	c("HLEN", "key", gHash, kRead, k1, "字段数", "Number of fields"),
	c("HMGET", "key field [field ...]", gHash, kRead, k1, "取多个字段的值", "Get several fields"),
	c("HMSET", "key field value [field value ...]", gHash, kDML, k1, "设置多个字段（旧命令）", "Set several fields (deprecated)"),
	c("HPERSIST", "key FIELDS numfields field [field ...]", gHash, kDML, k1, "去掉字段的过期时间", "Remove field expiration"),
	c("HPEXPIRE", "key milliseconds [NX | XX | GT | LT] FIELDS numfields field [field ...]", gHash, kDML, k1, "设置字段的过期毫秒数", "Set field TTLs in milliseconds"),
	c("HPEXPIREAT", "key unix-time-milliseconds [NX | XX | GT | LT] FIELDS numfields field [field ...]", gHash, kDML, k1, "设置字段的过期时刻（毫秒）", "Set field expiration times in milliseconds"),
	c("HPEXPIRETIME", "key FIELDS numfields field [field ...]", gHash, kRead, k1, "字段的过期时刻（毫秒）", "Field expiration times in milliseconds"),
	c("HPTTL", "key FIELDS numfields field [field ...]", gHash, kRead, k1, "字段的剩余毫秒数", "Field TTLs in milliseconds"),
	c("HRANDFIELD", "key [count [WITHVALUES]]", gHash, kRead, k1, "随机取字段", "Random fields"),
	c("HSCAN", "key cursor [MATCH pattern] [COUNT count] [NOVALUES]", gHash, kRead, k1, "增量遍历字段", "Iterate fields"),
	c("HSET", "key field value [field value ...]", gHash, kDML, k1, "设置字段", "Set fields"),
	c("HSETEX", "key [FNX | FXX] [EX seconds | PX milliseconds | EXAT unix-time-seconds | PXAT unix-time-milliseconds | KEEPTTL] FIELDS numfields field value [field value ...]", gHash, kDML, k1, "设置字段并设置过期时间", "Set fields with expiration"),
	c("HSETNX", "key field value", gHash, kDML, k1, "字段不存在时设置", "Set a field only if absent"),
	c("HSTRLEN", "key field", gHash, kRead, k1, "字段值的字节数", "Length of a field value"),
	c("HTTL", "key FIELDS numfields field [field ...]", gHash, kRead, k1, "字段的剩余秒数", "Field TTLs in seconds"),
	c("HVALS", "key", gHash, kRead, k1, "全部字段值", "All values"),

	// ---------- list ----------
	c("BLMOVE", "source destination LEFT | RIGHT LEFT | RIGHT timeout", gList, kDML, k12, "阻塞地弹出并推入另一个列表", "Blocking LMOVE").blocking(),
	c("BLMPOP", "timeout numkeys key [key ...] LEFT | RIGHT [COUNT count]", gList, kDML, kNum(2), "阻塞地从多个列表弹出", "Blocking LMPOP").blocking(),
	c("BLPOP", "key [key ...] timeout", gList, kDML, kAllButLast, "阻塞地弹出头部元素", "Blocking pop from the head").blocking(),
	c("BRPOP", "key [key ...] timeout", gList, kDML, kAllButLast, "阻塞地弹出尾部元素", "Blocking pop from the tail").blocking(),
	c("BRPOPLPUSH", "source destination timeout", gList, kDML, k12, "阻塞地弹出尾部并推入另一个列表（旧命令）", "Blocking RPOPLPUSH (deprecated)").blocking(),
	c("LINDEX", "key index", gList, kRead, k1, "按下标取元素", "Get an element by index"),
	c("LINSERT", "key BEFORE | AFTER pivot element", gList, kDML, k1, "在指定元素的前后插入", "Insert before or after an element"),
	c("LLEN", "key", gList, kRead, k1, "列表长度", "Length of a list"),
	c("LMOVE", "source destination LEFT | RIGHT LEFT | RIGHT", gList, kDML, k12, "弹出并推入另一个列表", "Pop from one list and push to another"),
	c("LMPOP", "numkeys key [key ...] LEFT | RIGHT [COUNT count]", gList, kDML, kNum(1), "从第一个非空列表弹出", "Pop from the first non-empty list"),
	c("LPOP", "key [count]", gList, kDML, k1, "弹出头部元素", "Pop from the head"),
	c("LPOS", "key element [RANK rank] [COUNT num-matches] [MAXLEN len]", gList, kRead, k1, "元素的下标", "Index of an element"),
	c("LPUSH", "key element [element ...]", gList, kDML, k1, "插入到头部", "Prepend elements"),
	c("LPUSHX", "key element [element ...]", gList, kDML, k1, "列表存在时插入到头部", "Prepend only if the list exists"),
	c("LRANGE", "key start stop", gList, kRead, k1, "取一段元素", "Get a range of elements"),
	c("LREM", "key count element", gList, kDML, k1, "删除等于某值的元素", "Remove matching elements"),
	c("LSET", "key index element", gList, kDML, k1, "按下标设置元素", "Set an element by index"),
	c("LTRIM", "key start stop", gList, kDML, k1, "只保留一段", "Trim to a range"),
	c("RPOP", "key [count]", gList, kDML, k1, "弹出尾部元素", "Pop from the tail"),
	c("RPOPLPUSH", "source destination", gList, kDML, k12, "弹出尾部并推入另一个列表（旧命令）", "Pop and push to another list (deprecated)"),
	c("RPUSH", "key element [element ...]", gList, kDML, k1, "追加到尾部", "Append elements"),
	c("RPUSHX", "key element [element ...]", gList, kDML, k1, "列表存在时追加到尾部", "Append only if the list exists"),

	// ---------- set ----------
	c("SADD", "key member [member ...]", gSet, kDML, k1, "添加成员", "Add members"),
	c("SCARD", "key", gSet, kRead, k1, "成员数", "Number of members"),
	c("SDIFF", "key [key ...]", gSet, kRead, kAll, "差集", "Set difference"),
	c("SDIFFSTORE", "destination key [key ...]", gSet, kDML, kAll, "差集并保存", "Store a set difference"),
	c("SINTER", "key [key ...]", gSet, kRead, kAll, "交集", "Set intersection"),
	c("SINTERCARD", "numkeys key [key ...] [LIMIT limit]", gSet, kRead, kNum(1), "交集的成员数", "Intersection cardinality"),
	c("SINTERSTORE", "destination key [key ...]", gSet, kDML, kAll, "交集并保存", "Store an intersection"),
	c("SISMEMBER", "key member", gSet, kRead, k1, "是否是成员", "Whether a member exists"),
	c("SMEMBERS", "key", gSet, kRead, k1, "全部成员", "All members"),
	c("SMISMEMBER", "key member [member ...]", gSet, kRead, k1, "多个成员是否存在", "Whether several members exist"),
	c("SMOVE", "source destination member", gSet, kDML, k12, "把成员移到另一个集合", "Move a member to another set"),
	c("SPOP", "key [count]", gSet, kDML, k1, "随机弹出成员", "Pop random members"),
	c("SRANDMEMBER", "key [count]", gSet, kRead, k1, "随机取成员", "Random members"),
	c("SREM", "key member [member ...]", gSet, kDML, k1, "删除成员", "Remove members"),
	c("SSCAN", "key cursor [MATCH pattern] [COUNT count]", gSet, kRead, k1, "增量遍历成员", "Iterate members"),
	c("SUNION", "key [key ...]", gSet, kRead, kAll, "并集", "Set union"),
	c("SUNIONSTORE", "destination key [key ...]", gSet, kDML, kAll, "并集并保存", "Store a union"),

	// ---------- sorted set ----------
	c("BZMPOP", "timeout numkeys key [key ...] MIN | MAX [COUNT count]", gZSet, kDML, kNum(2), "阻塞地从多个有序集合弹出", "Blocking ZMPOP").blocking(),
	c("BZPOPMAX", "key [key ...] timeout", gZSet, kDML, kAllButLast, "阻塞地弹出分数最高的成员", "Blocking pop of the highest score").blocking(),
	c("BZPOPMIN", "key [key ...] timeout", gZSet, kDML, kAllButLast, "阻塞地弹出分数最低的成员", "Blocking pop of the lowest score").blocking(),
	c("ZADD", "key [NX | XX] [GT | LT] [CH] [INCR] score member [score member ...]", gZSet, kDML, k1, "添加成员或更新分数", "Add members or update scores"),
	c("ZCARD", "key", gZSet, kRead, k1, "成员数", "Number of members"),
	c("ZCOUNT", "key min max", gZSet, kRead, k1, "分数区间内的成员数", "Count members in a score range"),
	c("ZDIFF", "numkeys key [key ...] [WITHSCORES]", gZSet, kRead, kNum(1), "差集", "Difference"),
	c("ZDIFFSTORE", "destination numkeys key [key ...]", gZSet, kDML, kDestNum(2), "差集并保存", "Store a difference"),
	c("ZINCRBY", "key increment member", gZSet, kDML, k1, "成员的分数加上指定的数", "Increment a member's score"),
	c("ZINTER", "numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM | MIN | MAX] [WITHSCORES]", gZSet, kRead, kNum(1), "交集", "Intersection"),
	c("ZINTERCARD", "numkeys key [key ...] [LIMIT limit]", gZSet, kRead, kNum(1), "交集的成员数", "Intersection cardinality"),
	c("ZINTERSTORE", "destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM | MIN | MAX]", gZSet, kDML, kDestNum(2), "交集并保存", "Store an intersection"),
	c("ZLEXCOUNT", "key min max", gZSet, kRead, k1, "字典序区间内的成员数", "Count members in a lexicographical range"),
	c("ZMPOP", "numkeys key [key ...] MIN | MAX [COUNT count]", gZSet, kDML, kNum(1), "从第一个非空有序集合弹出", "Pop from the first non-empty sorted set"),
	c("ZMSCORE", "key member [member ...]", gZSet, kRead, k1, "多个成员的分数", "Scores of several members"),
	c("ZPOPMAX", "key [count]", gZSet, kDML, k1, "弹出分数最高的成员", "Pop the highest scores"),
	c("ZPOPMIN", "key [count]", gZSet, kDML, k1, "弹出分数最低的成员", "Pop the lowest scores"),
	c("ZRANDMEMBER", "key [count [WITHSCORES]]", gZSet, kRead, k1, "随机取成员", "Random members"),
	c("ZRANGE", "key start stop [BYSCORE | BYLEX] [REV] [LIMIT offset count] [WITHSCORES]", gZSet, kRead, k1, "按名次、分数或字典序取成员", "Members by rank, score or lexicographical order"),
	c("ZRANGEBYLEX", "key min max [LIMIT offset count]", gZSet, kRead, k1, "按字典序区间取成员（旧命令）", "Members in a lexicographical range (deprecated)"),
	c("ZRANGEBYSCORE", "key min max [WITHSCORES] [LIMIT offset count]", gZSet, kRead, k1, "按分数区间取成员（旧命令）", "Members in a score range (deprecated)"),
	c("ZRANGESTORE", "dst src min max [BYSCORE | BYLEX] [REV] [LIMIT offset count]", gZSet, kDML, k12, "取一段成员并保存", "Store a range of members"),
	c("ZRANK", "key member [WITHSCORE]", gZSet, kRead, k1, "成员的名次", "Rank of a member"),
	c("ZREM", "key member [member ...]", gZSet, kDML, k1, "删除成员", "Remove members"),
	c("ZREMRANGEBYLEX", "key min max", gZSet, kDML, k1, "删除字典序区间内的成员", "Remove a lexicographical range"),
	c("ZREMRANGEBYRANK", "key start stop", gZSet, kDML, k1, "删除名次区间内的成员", "Remove a rank range"),
	c("ZREMRANGEBYSCORE", "key min max", gZSet, kDML, k1, "删除分数区间内的成员", "Remove a score range"),
	c("ZREVRANGE", "key start stop [WITHSCORES]", gZSet, kRead, k1, "按名次倒序取成员（旧命令）", "Members in reverse rank order (deprecated)"),
	c("ZREVRANGEBYLEX", "key max min [LIMIT offset count]", gZSet, kRead, k1, "按字典序倒序取成员（旧命令）", "Reverse lexicographical range (deprecated)"),
	c("ZREVRANGEBYSCORE", "key max min [WITHSCORES] [LIMIT offset count]", gZSet, kRead, k1, "按分数倒序取成员（旧命令）", "Reverse score range (deprecated)"),
	c("ZREVRANK", "key member [WITHSCORE]", gZSet, kRead, k1, "成员的倒序名次", "Reverse rank of a member"),
	c("ZSCAN", "key cursor [MATCH pattern] [COUNT count]", gZSet, kRead, k1, "增量遍历成员与分数", "Iterate members and scores"),
	c("ZSCORE", "key member", gZSet, kRead, k1, "成员的分数", "Score of a member"),
	c("ZUNION", "numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM | MIN | MAX] [WITHSCORES]", gZSet, kRead, kNum(1), "并集", "Union"),
	c("ZUNIONSTORE", "destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM | MIN | MAX]", gZSet, kDML, kDestNum(2), "并集并保存", "Store a union"),

	// ---------- stream ----------
	c("XACK", "key group id [id ...]", gStream, kDML, k1, "确认消息已处理", "Acknowledge messages"),
	c("XACKDEL", "key group [KEEPREF | DELREF | ACKED] IDS numids id [id ...]", gStream, kDML, k1, "确认并删除消息", "Acknowledge and delete messages"),
	c("XADD", "key [NOMKSTREAM] [MAXLEN | MINID [= | ~] threshold [LIMIT count]] * | id field value [field value ...]", gStream, kDML, k1, "追加消息", "Append a message"),
	c("XAUTOCLAIM", "key group consumer min-idle-time start [COUNT count] [JUSTID]", gStream, kDML, k1, "自动转移长时间未确认的消息", "Claim idle pending messages"),
	c("XCLAIM", "key group consumer min-idle-time id [id ...] [IDLE ms] [TIME unix-time-milliseconds] [RETRYCOUNT count] [FORCE] [JUSTID] [LASTID lastid]", gStream, kDML, k1, "转移待确认消息的归属", "Claim pending messages"),
	c("XDEL", "key id [id ...]", gStream, kDML, k1, "删除消息", "Delete messages"),
	c("XDELEX", "key [KEEPREF | DELREF | ACKED] IDS numids id [id ...]", gStream, kDML, k1, "删除消息并处理消费组引用", "Delete messages with a reference policy"),
	c("XGROUP CREATE", "key group id | $ [MKSTREAM] [ENTRIESREAD entries-read]", gStream, kDML, kSub, "新建消费组", "Create a consumer group"),
	c("XGROUP CREATECONSUMER", "key group consumer", gStream, kDML, kSub, "新建消费者", "Create a consumer"),
	c("XGROUP DELCONSUMER", "key group consumer", gStream, kDML, kSub, "删除消费者", "Delete a consumer"),
	c("XGROUP DESTROY", "key group", gStream, kDML, kSub, "删除消费组", "Destroy a consumer group").danger(dDangerous, "删除消费组及其全部待确认消息"),
	c("XGROUP SETID", "key group id | $ [ENTRIESREAD entries-read]", gStream, kDML, kSub, "设置消费组的最后递送 ID", "Set a group's last delivered ID"),
	c("XINFO CONSUMERS", "key group", gStream, kRead, kSub, "消费组里的消费者", "Consumers of a group"),
	c("XINFO GROUPS", "key", gStream, kRead, kSub, "消费组列表", "Consumer groups of a stream"),
	c("XINFO STREAM", "key [FULL [COUNT count]]", gStream, kRead, kSub, "Stream 的信息", "Stream information"),
	c("XLEN", "key", gStream, kRead, k1, "消息数", "Number of messages"),
	c("XPENDING", "key group [[IDLE min-idle-time] start end count [consumer]]", gStream, kRead, k1, "待确认的消息", "Pending messages"),
	c("XRANGE", "key start end [COUNT count]", gStream, kRead, k1, "按 ID 区间取消息", "Messages in an ID range"),
	c("XREAD", "[COUNT count] [BLOCK milliseconds] STREAMS key [key ...] id [id ...]", gStream, kRead, kSpecial("xread"), "读取消息", "Read messages"),
	c("XREADGROUP", "GROUP group consumer [COUNT count] [BLOCK milliseconds] [NOACK] STREAMS key [key ...] id [id ...]", gStream, kDML, kSpecial("xread"), "以消费组身份读取消息", "Read messages as a consumer group"),
	c("XREVRANGE", "key end start [COUNT count]", gStream, kRead, k1, "按 ID 倒序取消息", "Messages in reverse ID order"),
	c("XSETID", "key last-id [ENTRIESADDED entries-added] [MAXDELETEDID max-deleted-id]", gStream, kDML, k1, "设置 Stream 的最后 ID", "Set the last ID of a stream"),
	c("XTRIM", "key MAXLEN | MINID [= | ~] threshold [LIMIT count]", gStream, kDML, k1, "裁剪 Stream", "Trim a stream"),

	// ---------- generic ----------
	c("COPY", "source destination [DB destination-db] [REPLACE]", gGeneric, kDML, kSpecial("copy"), "复制键", "Copy a key"),
	c("DEL", "key [key ...]", gGeneric, kDML, kAll, "删除键", "Delete keys"),
	c("DUMP", "key", gGeneric, kRead, k1, "把键的值序列化", "Serialize the value of a key"),
	c("EXISTS", "key [key ...]", gGeneric, kRead, kAll, "键是否存在", "Whether keys exist"),
	c("EXPIRE", "key seconds [NX | XX | GT | LT]", gGeneric, kDML, k1, "设置过期秒数", "Set a TTL in seconds"),
	c("EXPIREAT", "key unix-time-seconds [NX | XX | GT | LT]", gGeneric, kDML, k1, "设置过期时刻", "Set an expiration time"),
	c("EXPIRETIME", "key", gGeneric, kRead, k1, "过期时刻", "Expiration time"),
	c("KEYS", "pattern", gGeneric, kRead, kIncomplete, "按模式列出键（禁止，请用 SCAN）", "List keys by pattern (use SCAN)").danger(dForbidden, "KEYS 会阻塞整个服务器，请改用 SCAN（例如 SCAN 0 MATCH user:* COUNT 1000）"),
	c("MIGRATE", "host port key | \"\" destination-db timeout [COPY] [REPLACE] [AUTH password | AUTH2 username password] [KEYS key [key ...]]", gGeneric, kDML, kIncomplete, "把键迁移到另一台服务器", "Migrate keys to another server").danger(dForbidden, "会让服务器去连接任意地址"),
	c("MOVE", "key db", gGeneric, kDML, kSpecial("move"), "把键移到另一个逻辑库", "Move a key to another database"),
	c("OBJECT ENCODING", "key", gGeneric, kRead, kSub, "键的内部编码", "Internal encoding of a key"),
	c("OBJECT FREQ", "key", gGeneric, kRead, kSub, "键的访问频率（LFU）", "Access frequency (LFU)"),
	c("OBJECT HELP", "", gGeneric, kRead, kNone, "OBJECT 子命令的帮助", "Help for OBJECT"),
	c("OBJECT IDLETIME", "key", gGeneric, kRead, kSub, "键的空闲秒数", "Idle time of a key"),
	c("OBJECT REFCOUNT", "key", gGeneric, kRead, kSub, "值的引用计数", "Reference count of a value"),
	c("PERSIST", "key", gGeneric, kDML, k1, "去掉过期时间", "Remove the expiration"),
	c("PEXPIRE", "key milliseconds [NX | XX | GT | LT]", gGeneric, kDML, k1, "设置过期毫秒数", "Set a TTL in milliseconds"),
	c("PEXPIREAT", "key unix-time-milliseconds [NX | XX | GT | LT]", gGeneric, kDML, k1, "设置过期时刻（毫秒）", "Set an expiration time in milliseconds"),
	c("PEXPIRETIME", "key", gGeneric, kRead, k1, "过期时刻（毫秒）", "Expiration time in milliseconds"),
	c("PTTL", "key", gGeneric, kRead, k1, "剩余毫秒数", "TTL in milliseconds"),
	c("RANDOMKEY", "", gGeneric, kRead, kIncomplete, "随机返回一个键", "A random key"),
	c("RENAME", "key newkey", gGeneric, kDML, k12, "改名（覆盖已有的同名键）", "Rename a key"),
	c("RENAMENX", "key newkey", gGeneric, kDML, k12, "新名字不存在时改名", "Rename only if the new key does not exist"),
	c("RESTORE", "key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]", gGeneric, kDML, k1, "用 DUMP 的结果还原键", "Create a key from DUMP output"),
	c("SCAN", "cursor [MATCH pattern] [COUNT count] [TYPE type]", gGeneric, kRead, kIncomplete, "增量遍历键", "Iterate keys"),
	c("SORT", "key [BY pattern] [LIMIT offset count] [GET pattern [GET pattern ...]] [ASC | DESC] [ALPHA] [STORE destination]", gGeneric, kRead, kSpecial("sort"), "排序（带 STORE 时保存结果）", "Sort (STORE saves the result)"),
	c("SORT_RO", "key [BY pattern] [LIMIT offset count] [GET pattern [GET pattern ...]] [ASC | DESC] [ALPHA]", gGeneric, kRead, kSpecial("sort"), "只读排序", "Read-only sort"),
	c("TOUCH", "key [key ...]", gGeneric, kRead, kAll, "更新最后访问时间", "Update the last access time"),
	c("TTL", "key", gGeneric, kRead, k1, "剩余秒数", "TTL in seconds"),
	c("TYPE", "key", gGeneric, kRead, k1, "键的类型", "Type of a key"),
	c("UNLINK", "key [key ...]", gGeneric, kDML, kAll, "在后台删除键", "Delete keys asynchronously"),
	c("WAIT", "numreplicas timeout", gGeneric, kRead, kNone, "等待写入同步到从节点", "Wait for replication").blocking(),
	c("WAITAOF", "numlocal numreplicas timeout", gGeneric, kRead, kNone, "等待写入落盘", "Wait for AOF fsync").blocking(),

	// ---------- geo ----------
	c("GEOADD", "key [NX | XX] [CH] longitude latitude member [longitude latitude member ...]", gGeo, kDML, k1, "添加位置", "Add locations"),
	c("GEODIST", "key member1 member2 [M | KM | FT | MI]", gGeo, kRead, k1, "两个位置的距离", "Distance between two members"),
	c("GEOHASH", "key [member [member ...]]", gGeo, kRead, k1, "位置的 Geohash", "Geohash of members"),
	c("GEOPOS", "key [member [member ...]]", gGeo, kRead, k1, "位置的经纬度", "Coordinates of members"),
	c("GEORADIUS", "key longitude latitude radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC] [STORE key | STOREDIST key]", gGeo, kRead, kSpecial("georadius"), "按半径查询（旧命令）", "Query by radius (deprecated)"),
	c("GEORADIUS_RO", "key longitude latitude radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC]", gGeo, kRead, k1, "只读的半径查询（旧命令）", "Read-only radius query (deprecated)"),
	c("GEORADIUSBYMEMBER", "key member radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC] [STORE key | STOREDIST key]", gGeo, kRead, kSpecial("georadius"), "以成员为中心按半径查询（旧命令）", "Query by radius around a member (deprecated)"),
	c("GEORADIUSBYMEMBER_RO", "key member radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC]", gGeo, kRead, k1, "只读的成员半径查询（旧命令）", "Read-only member radius query (deprecated)"),
	c("GEOSEARCH", "key FROMMEMBER member | FROMLONLAT longitude latitude BYRADIUS radius M | KM | FT | MI | BYBOX width height M | KM | FT | MI [ASC | DESC] [COUNT count [ANY]] [WITHCOORD] [WITHDIST] [WITHHASH]", gGeo, kRead, k1, "按半径或矩形查询", "Search by radius or box"),
	c("GEOSEARCHSTORE", "destination source FROMMEMBER member | FROMLONLAT longitude latitude BYRADIUS radius M | KM | FT | MI | BYBOX width height M | KM | FT | MI [ASC | DESC] [COUNT count [ANY]] [STOREDIST]", gGeo, kDML, k12, "查询并保存结果", "Search and store the result"),

	// ---------- pub/sub ----------
	c("PSUBSCRIBE", "pattern [pattern ...]", gPubSub, kRead, kNone, "按模式订阅频道", "Subscribe to channel patterns").danger(dForbidden, reasonSubscribe),
	c("PUBLISH", "channel message", gPubSub, kDML, kNone, "发布消息", "Publish a message"),
	c("PUBSUB CHANNELS", "[pattern]", gPubSub, kRead, kNone, "活跃的频道", "Active channels"),
	c("PUBSUB NUMPAT", "", gPubSub, kRead, kNone, "模式订阅数", "Number of pattern subscriptions"),
	c("PUBSUB NUMSUB", "[channel [channel ...]]", gPubSub, kRead, kNone, "频道的订阅者数", "Subscribers of channels"),
	c("PUBSUB SHARDCHANNELS", "[pattern]", gPubSub, kRead, kNone, "活跃的分片频道", "Active shard channels"),
	c("PUBSUB SHARDNUMSUB", "[shardchannel [shardchannel ...]]", gPubSub, kRead, kNone, "分片频道的订阅者数", "Subscribers of shard channels"),
	c("PUNSUBSCRIBE", "[pattern [pattern ...]]", gPubSub, kRead, kNone, "取消模式订阅", "Unsubscribe from patterns").danger(dForbidden, reasonSubscribe),
	c("SPUBLISH", "shardchannel message", gPubSub, kDML, kNone, "向分片频道发布消息", "Publish to a shard channel"),
	c("SSUBSCRIBE", "shardchannel [shardchannel ...]", gPubSub, kRead, kNone, "订阅分片频道", "Subscribe to shard channels").danger(dForbidden, reasonSubscribe),
	c("SUBSCRIBE", "channel [channel ...]", gPubSub, kRead, kNone, "订阅频道", "Subscribe to channels").danger(dForbidden, reasonSubscribe),
	c("SUNSUBSCRIBE", "[shardchannel [shardchannel ...]]", gPubSub, kRead, kNone, "取消分片频道订阅", "Unsubscribe from shard channels").danger(dForbidden, reasonSubscribe),
	c("UNSUBSCRIBE", "[channel [channel ...]]", gPubSub, kRead, kNone, "取消订阅", "Unsubscribe from channels").danger(dForbidden, reasonSubscribe),

	// ---------- transactions ----------
	c("BEGIN", "", gTx, kTx, kNone, "开始事务（同 MULTI）", "Start a transaction (MULTI)"),
	c("COMMIT", "", gTx, kTx, kNone, "提交事务（同 EXEC）", "Commit the transaction (EXEC)"),
	c("DISCARD", "", gTx, kTx, kNone, "放弃事务", "Discard the transaction"),
	c("EXEC", "", gTx, kTx, kNone, "执行事务里排队的命令", "Execute the queued commands"),
	c("MULTI", "", gTx, kTx, kNone, "开始事务", "Start a transaction"),
	c("ROLLBACK", "", gTx, kTx, kNone, "放弃事务（同 DISCARD）", "Roll back the transaction (DISCARD)"),
	c("UNWATCH", "", gTx, kTx, kNone, "取消监视", "Forget the watched keys"),
	c("WATCH", "key [key ...]", gTx, kTx, kAll, "监视键（事务的乐观锁）", "Watch keys for a transaction"),

	// ---------- scripting ----------
	c("EVAL", "script numkeys [key [key ...]] [arg [arg ...]]", gScript, kDML, kIncomplete, "执行 Lua 脚本", "Run a Lua script").danger(dForbidden, reasonScript),
	c("EVAL_RO", "script numkeys [key [key ...]] [arg [arg ...]]", gScript, kDML, kIncomplete, "执行只读 Lua 脚本", "Run a read-only Lua script").danger(dForbidden, reasonScript),
	c("EVALSHA", "sha1 numkeys [key [key ...]] [arg [arg ...]]", gScript, kDML, kIncomplete, "按摘要执行已缓存的脚本", "Run a cached script").danger(dForbidden, reasonScript),
	c("EVALSHA_RO", "sha1 numkeys [key [key ...]] [arg [arg ...]]", gScript, kDML, kIncomplete, "按摘要执行只读脚本", "Run a cached read-only script").danger(dForbidden, reasonScript),
	c("FCALL", "function numkeys [key [key ...]] [arg [arg ...]]", gScript, kDML, kIncomplete, "调用函数", "Call a function").danger(dForbidden, reasonScript),
	c("FCALL_RO", "function numkeys [key [key ...]] [arg [arg ...]]", gScript, kDML, kIncomplete, "调用只读函数", "Call a read-only function").danger(dForbidden, reasonScript),
	c("FUNCTION DELETE", "library-name", gScript, kAdmin, kNone, "删除函数库", "Delete a library").danger(dForbidden, reasonScript),
	c("FUNCTION DUMP", "", gScript, kRead, kNone, "导出全部函数库", "Dump all libraries"),
	c("FUNCTION FLUSH", "[ASYNC | SYNC]", gScript, kAdmin, kNone, "删除全部函数库", "Delete all libraries").danger(dForbidden, reasonScript),
	c("FUNCTION KILL", "", gScript, kAdmin, kNone, "终止正在运行的函数", "Kill the running function").danger(dConfirm, "终止正在运行的函数"),
	c("FUNCTION LIST", "[LIBRARYNAME library-name-pattern] [WITHCODE]", gScript, kRead, kNone, "列出函数库", "List libraries"),
	c("FUNCTION LOAD", "[REPLACE] function-code", gScript, kAdmin, kNone, "加载函数库", "Load a library").danger(dForbidden, reasonScript),
	c("FUNCTION RESTORE", "serialized-value [FLUSH | APPEND | REPLACE]", gScript, kAdmin, kNone, "还原函数库", "Restore libraries").danger(dForbidden, reasonScript),
	c("FUNCTION STATS", "", gScript, kRead, kNone, "函数引擎的运行状态", "Function engine status"),
	c("SCRIPT DEBUG", "YES | SYNC | NO", gScript, kAdmin, kNone, "脚本调试模式", "Script debug mode").danger(dForbidden, reasonScript),
	c("SCRIPT EXISTS", "sha1 [sha1 ...]", gScript, kRead, kNone, "脚本是否已缓存", "Whether scripts are cached"),
	c("SCRIPT FLUSH", "[ASYNC | SYNC]", gScript, kAdmin, kNone, "清空脚本缓存", "Flush the script cache").danger(dForbidden, reasonScript),
	c("SCRIPT KILL", "", gScript, kAdmin, kNone, "终止正在运行的脚本", "Kill the running script").danger(dConfirm, "终止正在运行的脚本"),
	c("SCRIPT LOAD", "script", gScript, kAdmin, kNone, "缓存脚本", "Load a script into the cache").danger(dForbidden, reasonScript),

	// ---------- connection ----------
	c("AUTH", "[username] password", gConn, kSession, kNone, "认证", "Authenticate").danger(dForbidden, reasonProtocol),
	c("CLIENT CACHING", "YES | NO", gConn, kSession, kNone, "客户端缓存跟踪", "Client-side caching").danger(dForbidden, reasonProtocol),
	c("CLIENT GETNAME", "", gConn, kRead, kNone, "当前连接的名字", "Name of the connection"),
	c("CLIENT GETREDIR", "", gConn, kRead, kNone, "跟踪通知的重定向目标", "Tracking redirection target"),
	c("CLIENT ID", "", gConn, kRead, kNone, "当前连接的 ID", "ID of the connection"),
	c("CLIENT INFO", "", gConn, kRead, kNone, "当前连接的信息", "Information about the connection"),
	c("CLIENT KILL", "[ID client-id] [TYPE NORMAL | MASTER | REPLICA | PUBSUB] [USER username] [ADDR ip:port] [LADDR ip:port] [SKIPME YES | NO] [MAXAGE maxage]", gConn, kAdmin, kNone, "断开客户端连接", "Kill client connections").danger(dConfirm, "断开其他客户端的连接"),
	c("CLIENT LIST", "[TYPE NORMAL | MASTER | REPLICA | PUBSUB] [ID client-id [client-id ...]]", gConn, kRead, kNone, "客户端列表", "List clients"),
	c("CLIENT NO-EVICT", "ON | OFF", gConn, kSession, kNone, "当前连接不被淘汰", "Exempt the connection from eviction"),
	c("CLIENT NO-TOUCH", "ON | OFF", gConn, kSession, kNone, "当前连接的命令不更新访问时间", "Do not alter access times"),
	c("CLIENT PAUSE", "timeout [WRITE | ALL]", gConn, kAdmin, kNone, "暂停全部客户端的命令", "Pause all clients").danger(dConfirm, "暂停全部客户端的命令"),
	c("CLIENT REPLY", "ON | OFF | SKIP", gConn, kSession, kNone, "关闭或跳过回复", "Disable replies").danger(dForbidden, reasonProtocol),
	c("CLIENT SETINFO", "LIB-NAME libname | LIB-VER libver", gConn, kSession, kNone, "设置客户端库的名字与版本", "Set client library info"),
	c("CLIENT SETNAME", "connection-name", gConn, kSession, kNone, "设置连接名", "Set the connection name"),
	c("CLIENT TRACKING", "ON | OFF [REDIRECT client-id] [PREFIX prefix [PREFIX prefix ...]] [BCAST] [OPTIN] [OPTOUT] [NOLOOP]", gConn, kSession, kNone, "客户端缓存跟踪", "Client-side caching tracking").danger(dForbidden, reasonProtocol),
	c("CLIENT TRACKINGINFO", "", gConn, kRead, kNone, "客户端缓存跟踪的状态", "Tracking status"),
	c("CLIENT UNBLOCK", "client-id [TIMEOUT | ERROR]", gConn, kAdmin, kNone, "解除客户端的阻塞", "Unblock a client"),
	c("CLIENT UNPAUSE", "", gConn, kAdmin, kNone, "恢复被暂停的客户端", "Resume paused clients"),
	c("ECHO", "message", gConn, kRead, kNone, "原样返回消息", "Echo a message"),
	c("HELLO", "[protover [AUTH username password] [SETNAME clientname]]", gConn, kSession, kNone, "握手并切换协议", "Handshake and switch protocol").danger(dForbidden, reasonProtocol),
	c("PING", "[message]", gConn, kRead, kNone, "测试连接", "Test the connection"),
	c("QUIT", "", gConn, kSession, kNone, "关闭连接", "Close the connection").danger(dForbidden, "关闭控制台标签即可，不需要 QUIT"),
	c("RESET", "", gConn, kSession, kNone, "重置连接状态", "Reset the connection").danger(dForbidden, reasonProtocol),
	c("SELECT", "index", gConn, kSession, kNone, "切换逻辑库", "Change the selected database"),

	// ---------- server ----------
	c("ACL CAT", "[category]", gServer, kRead, kNone, "命令类别", "Command categories"),
	c("ACL DELUSER", "username [username ...]", gServer, kAdmin, kNone, "删除 ACL 用户", "Delete ACL users").danger(dConfirm, "删除 ACL 用户"),
	c("ACL DRYRUN", "username command [arg [arg ...]]", gServer, kRead, kNone, "检查用户能否执行某条命令", "Check whether a user may run a command"),
	c("ACL GENPASS", "[bits]", gServer, kRead, kNone, "生成随机口令", "Generate a random password"),
	c("ACL GETUSER", "username", gServer, kRead, kNone, "用户的规则", "Rules of a user"),
	c("ACL LIST", "", gServer, kRead, kNone, "全部用户的规则", "Rules of all users"),
	c("ACL LOAD", "", gServer, kAdmin, kNone, "从 ACL 文件重新加载用户", "Reload users from the ACL file").danger(dConfirm, "从 ACL 文件重新加载用户，会丢弃内存里尚未保存的改动"),
	c("ACL LOG", "[count | RESET]", gServer, kRead, kNone, "被拒绝的访问记录", "ACL security log"),
	c("ACL SAVE", "", gServer, kAdmin, kNone, "把用户保存到 ACL 文件", "Save users to the ACL file"),
	c("ACL SETUSER", "username [rule [rule ...]]", gServer, kAdmin, kNone, "新建或修改 ACL 用户", "Create or modify an ACL user").danger(dDangerous, "修改 ACL 用户的口令或权限"),
	c("ACL USERS", "", gServer, kRead, kNone, "用户名列表", "List usernames"),
	c("ACL WHOAMI", "", gServer, kRead, kNone, "当前用户", "Current user"),
	c("BGREWRITEAOF", "", gServer, kAdmin, kNone, "在后台重写 AOF", "Rewrite the AOF in the background"),
	c("BGSAVE", "[SCHEDULE]", gServer, kAdmin, kNone, "在后台保存 RDB", "Save an RDB snapshot in the background"),
	c("COMMAND", "", gServer, kRead, kNone, "全部命令的信息", "Details of all commands"),
	c("COMMAND COUNT", "", gServer, kRead, kNone, "命令数", "Number of commands"),
	c("COMMAND DOCS", "[command-name [command-name ...]]", gServer, kRead, kNone, "命令文档", "Command documentation"),
	c("COMMAND GETKEYS", "command [arg [arg ...]]", gServer, kRead, kNone, "命令里的键", "Extract the keys of a command"),
	c("COMMAND GETKEYSANDFLAGS", "command [arg [arg ...]]", gServer, kRead, kNone, "命令里的键与访问标志", "Extract keys and access flags"),
	c("COMMAND INFO", "[command-name [command-name ...]]", gServer, kRead, kNone, "命令信息", "Command details"),
	c("COMMAND LIST", "[FILTERBY MODULE module-name | ACLCAT category | PATTERN pattern]", gServer, kRead, kNone, "命令名列表", "List command names"),
	c("COMMANDLOG GET", "count SLOW | LARGE-REQUEST | LARGE-REPLY", gServer, kRead, kNone, "命令日志（Valkey）", "Command log (Valkey)"),
	c("COMMANDLOG LEN", "SLOW | LARGE-REQUEST | LARGE-REPLY", gServer, kRead, kNone, "命令日志条数（Valkey）", "Command log length (Valkey)"),
	c("COMMANDLOG RESET", "SLOW | LARGE-REQUEST | LARGE-REPLY", gServer, kAdmin, kNone, "清空命令日志（Valkey）", "Reset the command log (Valkey)"),
	c("CONFIG GET", "parameter [parameter ...]", gServer, kRead, kNone, "读取配置", "Read configuration"),
	c("CONFIG RESETSTAT", "", gServer, kAdmin, kNone, "重置统计数据", "Reset statistics"),
	c("CONFIG REWRITE", "", gServer, kAdmin, kNone, "把运行中的配置写回配置文件", "Rewrite the configuration file").danger(dConfirm, "把运行中的配置写回服务器上的配置文件"),
	c("CONFIG SET", "parameter value [parameter value ...]", gServer, kAdmin, kNone, "修改配置", "Change configuration").danger(dConfirm, "修改服务器配置"),
	c("DBSIZE", "", gServer, kRead, kNone, "当前逻辑库的键数", "Number of keys in the database"),
	c("DEBUG", "subcommand [argument ...]", gServer, kAdmin, kNone, "调试命令", "Debugging commands").danger(dForbidden, "可让服务器崩溃、休眠或改写内部状态"),
	c("FAILOVER", "[TO host port [FORCE]] [ABORT] [TIMEOUT milliseconds]", gServer, kAdmin, kNone, "主从切换", "Coordinated failover").danger(dForbidden, reasonReplicate),
	c("FLUSHALL", "[ASYNC | SYNC]", gServer, kDML, kIncomplete, "清空全部逻辑库", "Delete all keys of all databases").danger(dConfirm, "清空全部逻辑库的所有键"),
	c("FLUSHDB", "[ASYNC | SYNC]", gServer, kDML, kIncomplete, "清空当前逻辑库", "Delete all keys of the database").danger(dConfirm, "清空当前逻辑库的所有键"),
	c("INFO", "[section [section ...]]", gServer, kRead, kNone, "服务器信息与统计", "Server information and statistics"),
	c("LASTSAVE", "", gServer, kRead, kNone, "最近一次成功保存的时间", "Time of the last successful save"),
	c("LATENCY DOCTOR", "", gServer, kRead, kNone, "延迟分析报告", "Latency analysis report"),
	c("LATENCY GRAPH", "event", gServer, kRead, kNone, "延迟图", "Latency graph of an event"),
	c("LATENCY HISTOGRAM", "[command [command ...]]", gServer, kRead, kNone, "命令延迟分布", "Command latency histograms"),
	c("LATENCY HISTORY", "event", gServer, kRead, kNone, "事件的延迟历史", "Latency history of an event"),
	c("LATENCY LATEST", "", gServer, kRead, kNone, "最近的延迟事件", "Latest latency events"),
	c("LATENCY RESET", "[event [event ...]]", gServer, kAdmin, kNone, "重置延迟数据", "Reset latency data"),
	c("LOLWUT", "[VERSION version]", gServer, kRead, kNone, "版本与字符画", "Version and computer art"),
	c("MEMORY DOCTOR", "", gServer, kRead, kNone, "内存分析报告", "Memory report"),
	c("MEMORY MALLOC-STATS", "", gServer, kRead, kNone, "分配器统计", "Allocator statistics"),
	c("MEMORY PURGE", "", gServer, kAdmin, kNone, "让分配器归还空闲内存", "Purge allocator memory"),
	c("MEMORY STATS", "", gServer, kRead, kNone, "内存使用详情", "Memory usage details"),
	c("MEMORY USAGE", "key [SAMPLES count]", gServer, kRead, kSub, "键占用的内存", "Memory used by a key"),
	c("MODULE LIST", "", gServer, kRead, kNone, "已加载的模块", "Loaded modules"),
	c("MODULE LOAD", "path [arg [arg ...]]", gServer, kAdmin, kNone, "加载模块", "Load a module").danger(dForbidden, "加载任意动态库"),
	c("MODULE LOADEX", "path [CONFIG name value [CONFIG name value ...]] [ARGS args [args ...]]", gServer, kAdmin, kNone, "加载模块", "Load a module").danger(dForbidden, "加载任意动态库"),
	c("MODULE UNLOAD", "name", gServer, kAdmin, kNone, "卸载模块", "Unload a module").danger(dForbidden, "卸载模块会让依赖它的键不可用"),
	c("MONITOR", "", gServer, kRead, kNone, "实时打印服务器收到的命令", "Stream every command received").danger(dForbidden, reasonSubscribe),
	c("PSYNC", "replicationid offset", gServer, kAdmin, kNone, "复制同步", "Replication sync").danger(dForbidden, reasonInternal),
	c("REPLCONF", "[option value ...]", gServer, kAdmin, kNone, "复制配置", "Replication configuration").danger(dForbidden, reasonInternal),
	c("REPLICAOF", "host port | NO ONE", gServer, kAdmin, kNone, "设为另一台服务器的从节点", "Make the server a replica").danger(dForbidden, reasonReplicate),
	c("ROLE", "", gServer, kRead, kNone, "复制角色", "Replication role"),
	c("SAVE", "", gServer, kAdmin, kNone, "前台保存 RDB", "Save an RDB snapshot synchronously").danger(dConfirm, "前台保存 RDB，期间阻塞整个服务器"),
	c("SHUTDOWN", "[NOSAVE | SAVE] [NOW] [FORCE] [ABORT]", gServer, kAdmin, kNone, "关闭服务器", "Shut down the server").danger(dForbidden, "关闭服务器"),
	c("SLAVEOF", "host port | NO ONE", gServer, kAdmin, kNone, "设为从节点（旧命令）", "Make the server a replica (deprecated)").danger(dForbidden, reasonReplicate),
	c("SLOWLOG GET", "[count]", gServer, kRead, kNone, "慢日志", "Slow log entries"),
	c("SLOWLOG LEN", "", gServer, kRead, kNone, "慢日志条数", "Slow log length"),
	c("SLOWLOG RESET", "", gServer, kAdmin, kNone, "清空慢日志", "Reset the slow log"),
	c("SWAPDB", "index1 index2", gServer, kDML, kIncomplete, "交换两个逻辑库", "Swap two databases").danger(dConfirm, "交换两个逻辑库的全部数据"),
	c("SYNC", "", gServer, kAdmin, kNone, "复制同步", "Replication sync").danger(dForbidden, reasonInternal),
	c("TIME", "", gServer, kRead, kNone, "服务器时间", "Server time"),

	// ---------- cluster ----------
	c("ASKING", "", gCluster, kSession, kNone, "集群迁移中的重定向", "Redirection during slot migration").danger(dForbidden, reasonInternal),
	c("CLUSTER ADDSLOTS", "slot [slot ...]", gCluster, kAdmin, kNone, "分配槽", "Assign slots").danger(dForbidden, reasonTopology),
	c("CLUSTER ADDSLOTSRANGE", "start-slot end-slot [start-slot end-slot ...]", gCluster, kAdmin, kNone, "分配槽区间", "Assign slot ranges").danger(dForbidden, reasonTopology),
	c("CLUSTER BUMPEPOCH", "", gCluster, kAdmin, kNone, "提升配置纪元", "Advance the config epoch").danger(dForbidden, reasonTopology),
	c("CLUSTER COUNT-FAILURE-REPORTS", "node-id", gCluster, kRead, kNone, "节点的故障报告数", "Failure reports of a node"),
	c("CLUSTER COUNTKEYSINSLOT", "slot", gCluster, kRead, kNone, "槽里的键数", "Number of keys in a slot"),
	c("CLUSTER DELSLOTS", "slot [slot ...]", gCluster, kAdmin, kNone, "取消槽分配", "Unassign slots").danger(dForbidden, reasonTopology),
	c("CLUSTER DELSLOTSRANGE", "start-slot end-slot [start-slot end-slot ...]", gCluster, kAdmin, kNone, "取消槽区间分配", "Unassign slot ranges").danger(dForbidden, reasonTopology),
	c("CLUSTER FAILOVER", "[FORCE | TAKEOVER]", gCluster, kAdmin, kNone, "手动故障转移", "Manual failover").danger(dForbidden, reasonTopology),
	c("CLUSTER FLUSHSLOTS", "", gCluster, kAdmin, kNone, "清除本节点的槽", "Delete own slots").danger(dForbidden, reasonTopology),
	c("CLUSTER FORGET", "node-id", gCluster, kAdmin, kNone, "移除节点", "Remove a node").danger(dForbidden, reasonTopology),
	c("CLUSTER GETKEYSINSLOT", "slot count", gCluster, kRead, kIncomplete, "槽里的键", "Keys in a slot"),
	c("CLUSTER INFO", "", gCluster, kRead, kNone, "集群状态", "Cluster state"),
	c("CLUSTER KEYSLOT", "key", gCluster, kRead, kNone, "键所在的槽", "Hash slot of a key"),
	c("CLUSTER LINKS", "", gCluster, kRead, kNone, "集群总线连接", "Cluster bus links"),
	c("CLUSTER MEET", "ip port [cluster-bus-port]", gCluster, kAdmin, kNone, "加入节点", "Add a node").danger(dForbidden, reasonTopology),
	c("CLUSTER MYID", "", gCluster, kRead, kNone, "本节点的 ID", "ID of this node"),
	c("CLUSTER MYSHARDID", "", gCluster, kRead, kNone, "本节点的分片 ID", "Shard ID of this node"),
	c("CLUSTER NODES", "", gCluster, kRead, kNone, "节点列表", "Cluster nodes"),
	c("CLUSTER REPLICAS", "node-id", gCluster, kRead, kNone, "主节点的从节点", "Replicas of a master"),
	c("CLUSTER REPLICATE", "node-id", gCluster, kAdmin, kNone, "设为某主节点的从节点", "Make this node a replica").danger(dForbidden, reasonTopology),
	c("CLUSTER RESET", "[HARD | SOFT]", gCluster, kAdmin, kNone, "重置节点", "Reset a node").danger(dForbidden, reasonTopology),
	c("CLUSTER SAVECONFIG", "", gCluster, kAdmin, kNone, "保存集群配置", "Save the cluster config").danger(dForbidden, reasonTopology),
	c("CLUSTER SET-CONFIG-EPOCH", "config-epoch", gCluster, kAdmin, kNone, "设置配置纪元", "Set the config epoch").danger(dForbidden, reasonTopology),
	c("CLUSTER SETSLOT", "slot IMPORTING node-id | MIGRATING node-id | NODE node-id | STABLE", gCluster, kAdmin, kNone, "设置槽状态", "Set a slot state").danger(dForbidden, reasonTopology),
	c("CLUSTER SHARDS", "", gCluster, kRead, kNone, "分片信息", "Cluster shards"),
	c("CLUSTER SLAVES", "node-id", gCluster, kRead, kNone, "主节点的从节点（旧命令）", "Replicas of a master (deprecated)"),
	c("CLUSTER SLOT-STATS", "SLOTSRANGE start-slot end-slot | ORDERBY metric [LIMIT limit] [ASC | DESC]", gCluster, kRead, kNone, "各槽的统计（Valkey）", "Per-slot statistics (Valkey)"),
	c("CLUSTER SLOTS", "", gCluster, kRead, kNone, "槽与节点的对应（旧命令）", "Slot-to-node mapping (deprecated)"),
	c("READONLY", "", gCluster, kSession, kNone, "允许从节点读", "Allow reads from replicas").danger(dForbidden, reasonProtocol),
	c("READWRITE", "", gCluster, kSession, kNone, "取消从节点读", "Disallow reads from replicas").danger(dForbidden, reasonProtocol),

	// ---------- JSON ----------
	c("JSON.ARRAPPEND", "key path value [value ...]", gJSON, kDML, k1, "向数组末尾追加", "Append to an array"),
	c("JSON.ARRINDEX", "key path value [start [stop]]", gJSON, kRead, k1, "元素在数组中的下标", "Index of a value in an array"),
	c("JSON.ARRINSERT", "key path index value [value ...]", gJSON, kDML, k1, "向数组插入", "Insert into an array"),
	c("JSON.ARRLEN", "key [path]", gJSON, kRead, k1, "数组长度", "Length of an array"),
	c("JSON.ARRPOP", "key [path [index]]", gJSON, kDML, k1, "弹出数组元素", "Pop from an array"),
	c("JSON.ARRTRIM", "key path start stop", gJSON, kDML, k1, "裁剪数组", "Trim an array"),
	c("JSON.CLEAR", "key [path]", gJSON, kDML, k1, "清空容器或把数字置 0", "Clear containers or zero numbers"),
	c("JSON.DEBUG MEMORY", "key [path]", gJSON, kRead, kSub, "值占用的内存", "Memory used by a value"),
	c("JSON.DEL", "key [path]", gJSON, kDML, k1, "删除路径上的值", "Delete a value"),
	c("JSON.FORGET", "key [path]", gJSON, kDML, k1, "删除路径上的值（同 JSON.DEL）", "Delete a value (JSON.DEL)"),
	c("JSON.GET", "key [INDENT indent] [NEWLINE newline] [SPACE space] [path [path ...]]", gJSON, kRead, k1, "取 JSON 文档或路径上的值", "Get a JSON document or values"),
	c("JSON.MERGE", "key path value", gJSON, kDML, k1, "合并 JSON", "Merge a JSON value"),
	c("JSON.MGET", "key [key ...] path", gJSON, kRead, kAllButLast, "从多个文档取同一路径", "Get a path from several documents"),
	c("JSON.MSET", "key path value [key path value ...]", gJSON, kDML, kRange(1, -1, 3), "设置多个文档的值", "Set values in several documents"),
	c("JSON.NUMINCRBY", "key path value", gJSON, kDML, k1, "数字加上指定的数", "Increment a number"),
	c("JSON.NUMMULTBY", "key path value", gJSON, kDML, k1, "数字乘以指定的数", "Multiply a number"),
	c("JSON.OBJKEYS", "key [path]", gJSON, kRead, k1, "对象的键", "Keys of an object"),
	c("JSON.OBJLEN", "key [path]", gJSON, kRead, k1, "对象的键数", "Number of keys of an object"),
	c("JSON.RESP", "key [path]", gJSON, kRead, k1, "以 RESP 形式返回", "Return in RESP form"),
	c("JSON.SET", "key path value [NX | XX]", gJSON, kDML, k1, "设置 JSON 值", "Set a JSON value"),
	c("JSON.STRAPPEND", "key [path] value", gJSON, kDML, k1, "向字符串追加", "Append to a string"),
	c("JSON.STRLEN", "key [path]", gJSON, kRead, k1, "字符串长度", "Length of a string"),
	c("JSON.TOGGLE", "key path", gJSON, kDML, k1, "布尔值取反", "Toggle a boolean"),
	c("JSON.TYPE", "key [path]", gJSON, kRead, k1, "值的类型", "Type of a value"),

	// ---------- search（Redis 查询引擎，只读命令与常用管理命令）----------
	c("FT._LIST", "", gSearch, kRead, kNone, "全文索引列表", "List indexes"),
	c("FT.AGGREGATE", "index query [...]", gSearch, kRead, kIncomplete, "聚合查询", "Aggregate query"),
	c("FT.ALIASADD", "alias index", gSearch, kDDL, kNone, "添加索引别名", "Add an index alias"),
	c("FT.ALIASDEL", "alias", gSearch, kDDL, kNone, "删除索引别名", "Delete an index alias"),
	c("FT.ALIASUPDATE", "alias index", gSearch, kDDL, kNone, "更新索引别名", "Update an index alias"),
	c("FT.ALTER", "index [SKIPINITIALSCAN] SCHEMA ADD attribute options [...]", gSearch, kDDL, kNone, "给索引增加字段", "Add fields to an index"),
	c("FT.CONFIG GET", "option", gSearch, kRead, kNone, "查询引擎配置", "Query engine configuration"),
	c("FT.CONFIG SET", "option value", gSearch, kAdmin, kNone, "修改查询引擎配置", "Change query engine configuration"),
	c("FT.CREATE", "index [ON HASH | JSON] [PREFIX count prefix [prefix ...]] [FILTER filter] [...] SCHEMA field_name [AS alias] TEXT | TAG | NUMERIC | GEO | VECTOR | GEOSHAPE [...]", gSearch, kDDL, kNone, "新建全文索引", "Create an index"),
	c("FT.DICTADD", "dict term [term ...]", gSearch, kDML, kNone, "向词典添加词", "Add terms to a dictionary"),
	c("FT.DICTDEL", "dict term [term ...]", gSearch, kDML, kNone, "从词典删除词", "Delete terms from a dictionary"),
	c("FT.DICTDUMP", "dict", gSearch, kRead, kNone, "词典的全部词", "Dump a dictionary"),
	c("FT.DROPINDEX", "index [DD]", gSearch, kDDL, kIncomplete, "删除全文索引", "Drop an index").danger(dDangerous, "删除全文索引（带 DD 时同时删除被索引的键）"),
	c("FT.EXPLAIN", "index query [DIALECT dialect]", gSearch, kRead, kNone, "查询的执行计划", "Explain a query"),
	c("FT.EXPLAINCLI", "index query [DIALECT dialect]", gSearch, kRead, kNone, "查询的执行计划（命令行格式）", "Explain a query (CLI format)"),
	c("FT.INFO", "index", gSearch, kRead, kNone, "索引信息", "Index information"),
	c("FT.PROFILE", "index SEARCH | AGGREGATE [LIMITED] QUERY query", gSearch, kRead, kIncomplete, "分析查询性能", "Profile a query"),
	c("FT.SEARCH", "index query [NOCONTENT] [VERBATIM] [...] [LIMIT offset num] [PARAMS nargs name value [name value ...]] [DIALECT dialect]", gSearch, kRead, kIncomplete, "全文检索", "Search an index"),
	c("FT.SPELLCHECK", "index query [DISTANCE distance] [TERMS INCLUDE | EXCLUDE dictionary [terms ...]] [DIALECT dialect]", gSearch, kRead, kNone, "拼写纠错建议", "Spelling suggestions"),
	c("FT.SYNDUMP", "index", gSearch, kRead, kNone, "同义词组", "Dump synonym groups"),
	c("FT.SYNUPDATE", "index synonym_group_id [SKIPINITIALSCAN] term [term ...]", gSearch, kDDL, kNone, "更新同义词组", "Update a synonym group"),
	c("FT.TAGVALS", "index field_name", gSearch, kRead, kNone, "标签字段的全部取值", "Distinct tag values"),

	// ---------- time series ----------
	c("TS.ADD", "key timestamp value [RETENTION retentionPeriod] [ENCODING COMPRESSED | UNCOMPRESSED] [CHUNK_SIZE size] [ON_DUPLICATE policy] [LABELS label value ...]", gTimeSeries, kDML, k1, "添加数据点", "Append a sample"),
	c("TS.ALTER", "key [RETENTION retentionPeriod] [CHUNK_SIZE size] [DUPLICATE_POLICY policy] [LABELS label value ...]", gTimeSeries, kDML, k1, "修改时间序列", "Alter a time series"),
	c("TS.CREATE", "key [RETENTION retentionPeriod] [ENCODING COMPRESSED | UNCOMPRESSED] [CHUNK_SIZE size] [DUPLICATE_POLICY policy] [LABELS label value ...]", gTimeSeries, kDML, k1, "新建时间序列", "Create a time series"),
	c("TS.CREATERULE", "sourceKey destKey AGGREGATION aggregator bucketDuration [alignTimestamp]", gTimeSeries, kDML, k12, "新建降采样规则", "Create a compaction rule"),
	c("TS.DECRBY", "key subtrahend [TIMESTAMP timestamp] [...]", gTimeSeries, kDML, k1, "最新值减去指定的数", "Decrease the latest value"),
	c("TS.DEL", "key fromTimestamp toTimestamp", gTimeSeries, kDML, k1, "删除时间区间内的数据点", "Delete samples in a range"),
	c("TS.DELETERULE", "sourceKey destKey", gTimeSeries, kDML, k12, "删除降采样规则", "Delete a compaction rule"),
	c("TS.GET", "key [LATEST]", gTimeSeries, kRead, k1, "最新的数据点", "Latest sample"),
	c("TS.INCRBY", "key addend [TIMESTAMP timestamp] [...]", gTimeSeries, kDML, k1, "最新值加上指定的数", "Increase the latest value"),
	c("TS.INFO", "key [DEBUG]", gTimeSeries, kRead, k1, "时间序列的信息", "Time series information"),
	c("TS.MADD", "key timestamp value [key timestamp value ...]", gTimeSeries, kDML, kRange(1, -1, 3), "向多个序列添加数据点", "Append samples to several series"),
	c("TS.MGET", "[LATEST] [WITHLABELS | SELECTED_LABELS label ...] FILTER filterExpr ...", gTimeSeries, kRead, kIncomplete, "按标签取多个序列的最新值", "Latest samples by labels"),
	c("TS.MRANGE", "fromTimestamp toTimestamp [...] FILTER filterExpr ...", gTimeSeries, kRead, kIncomplete, "按标签取多个序列的区间", "Ranges of several series by labels"),
	c("TS.MREVRANGE", "fromTimestamp toTimestamp [...] FILTER filterExpr ...", gTimeSeries, kRead, kIncomplete, "按标签倒序取多个序列的区间", "Reverse ranges by labels"),
	c("TS.QUERYINDEX", "filterExpr ...", gTimeSeries, kRead, kIncomplete, "按标签查找序列", "Find series by labels"),
	c("TS.RANGE", "key fromTimestamp toTimestamp [LATEST] [FILTER_BY_TS ts ...] [FILTER_BY_VALUE min max] [COUNT count] [[ALIGN align] AGGREGATION aggregator bucketDuration [BUCKETTIMESTAMP bt] [EMPTY]]", gTimeSeries, kRead, k1, "取时间区间内的数据点", "Samples in a time range"),
	c("TS.REVRANGE", "key fromTimestamp toTimestamp [...]", gTimeSeries, kRead, k1, "倒序取时间区间内的数据点", "Samples in reverse order"),

	// ---------- probabilistic ----------
	c("BF.ADD", "key item", gBloom, kDML, k1, "向布隆过滤器添加", "Add to a Bloom filter"),
	c("BF.CARD", "key", gBloom, kRead, k1, "布隆过滤器的基数", "Cardinality of a Bloom filter"),
	c("BF.EXISTS", "key item", gBloom, kRead, k1, "是否可能存在", "Whether an item may exist"),
	c("BF.INFO", "key [CAPACITY | SIZE | FILTERS | ITEMS | EXPANSION]", gBloom, kRead, k1, "布隆过滤器的信息", "Bloom filter information"),
	c("BF.INSERT", "key [CAPACITY capacity] [ERROR error] [EXPANSION expansion] [NOCREATE] [NONSCALING] ITEMS item [item ...]", gBloom, kDML, k1, "向布隆过滤器批量添加", "Add several items"),
	c("BF.MADD", "key item [item ...]", gBloom, kDML, k1, "向布隆过滤器添加多个", "Add several items"),
	c("BF.MEXISTS", "key item [item ...]", gBloom, kRead, k1, "多个元素是否可能存在", "Whether items may exist"),
	c("BF.RESERVE", "key error_rate capacity [EXPANSION expansion] [NONSCALING]", gBloom, kDML, k1, "新建布隆过滤器", "Create a Bloom filter"),
	c("CF.ADD", "key item", gBloom, kDML, k1, "向布谷鸟过滤器添加", "Add to a cuckoo filter"),
	c("CF.ADDNX", "key item", gBloom, kDML, k1, "不存在时添加", "Add if absent"),
	c("CF.COUNT", "key item", gBloom, kRead, k1, "元素可能出现的次数", "Approximate count of an item"),
	c("CF.DEL", "key item", gBloom, kDML, k1, "删除元素", "Delete an item"),
	c("CF.EXISTS", "key item", gBloom, kRead, k1, "是否可能存在", "Whether an item may exist"),
	c("CF.INFO", "key", gBloom, kRead, k1, "布谷鸟过滤器的信息", "Cuckoo filter information"),
	c("CF.MEXISTS", "key item [item ...]", gBloom, kRead, k1, "多个元素是否可能存在", "Whether items may exist"),
	c("CF.RESERVE", "key capacity [BUCKETSIZE bucketsize] [MAXITERATIONS maxiterations] [EXPANSION expansion]", gBloom, kDML, k1, "新建布谷鸟过滤器", "Create a cuckoo filter"),
	c("CMS.INCRBY", "key item increment [item increment ...]", gBloom, kDML, k1, "计数加上指定的数", "Increase counts"),
	c("CMS.INFO", "key", gBloom, kRead, k1, "Count-Min Sketch 的信息", "Count-Min Sketch information"),
	c("CMS.INITBYDIM", "key width depth", gBloom, kDML, k1, "按维度新建 Count-Min Sketch", "Create by dimensions"),
	c("CMS.INITBYPROB", "key error probability", gBloom, kDML, k1, "按误差新建 Count-Min Sketch", "Create by error rate"),
	c("CMS.MERGE", "destination numKeys source [source ...] [WEIGHTS weight [weight ...]]", gBloom, kDML, kDestNum(2), "合并 Count-Min Sketch", "Merge sketches"),
	c("CMS.QUERY", "key item [item ...]", gBloom, kRead, k1, "元素的计数", "Counts of items"),
	c("TDIGEST.ADD", "key value [value ...]", gBloom, kDML, k1, "向 t-digest 添加观测值", "Add observations"),
	c("TDIGEST.BYRANK", "key rank [rank ...]", gBloom, kRead, k1, "按名次取估计值", "Values by rank"),
	c("TDIGEST.BYREVRANK", "key reverse_rank [reverse_rank ...]", gBloom, kRead, k1, "按倒序名次取估计值", "Values by reverse rank"),
	c("TDIGEST.CDF", "key value [value ...]", gBloom, kRead, k1, "累积分布", "Cumulative distribution"),
	c("TDIGEST.CREATE", "key [COMPRESSION compression]", gBloom, kDML, k1, "新建 t-digest", "Create a t-digest"),
	c("TDIGEST.INFO", "key", gBloom, kRead, k1, "t-digest 的信息", "t-digest information"),
	c("TDIGEST.MAX", "key", gBloom, kRead, k1, "最大值", "Maximum"),
	c("TDIGEST.MERGE", "destination-key numkeys source-key [source-key ...] [COMPRESSION compression] [OVERRIDE]", gBloom, kDML, kDestNum(2), "合并 t-digest", "Merge t-digests"),
	c("TDIGEST.MIN", "key", gBloom, kRead, k1, "最小值", "Minimum"),
	c("TDIGEST.QUANTILE", "key quantile [quantile ...]", gBloom, kRead, k1, "分位数", "Quantiles"),
	c("TDIGEST.RANK", "key value [value ...]", gBloom, kRead, k1, "估计名次", "Estimated ranks"),
	c("TDIGEST.RESET", "key", gBloom, kDML, k1, "清空 t-digest", "Reset a t-digest"),
	c("TDIGEST.REVRANK", "key value [value ...]", gBloom, kRead, k1, "估计倒序名次", "Estimated reverse ranks"),
	c("TDIGEST.TRIMMED_MEAN", "key low_cut_quantile high_cut_quantile", gBloom, kRead, k1, "截尾平均数", "Trimmed mean"),
	c("TOPK.ADD", "key items [items ...]", gBloom, kDML, k1, "向 Top-K 添加", "Add to a Top-K"),
	c("TOPK.COUNT", "key item [item ...]", gBloom, kRead, k1, "估计计数", "Estimated counts"),
	c("TOPK.INCRBY", "key item increment [item increment ...]", gBloom, kDML, k1, "计数加上指定的数", "Increase counts"),
	c("TOPK.INFO", "key", gBloom, kRead, k1, "Top-K 的信息", "Top-K information"),
	c("TOPK.LIST", "key [WITHCOUNT]", gBloom, kRead, k1, "Top-K 列表", "Top-K items"),
	c("TOPK.QUERY", "key item [item ...]", gBloom, kRead, k1, "是否在 Top-K 里", "Whether items are in the Top-K"),
	c("TOPK.RESERVE", "key topk [width depth decay]", gBloom, kDML, k1, "新建 Top-K", "Create a Top-K"),

	// ---------- vector sets ----------
	c("VADD", "key [REDUCE dim] FP32 vector | VALUES num vector element [CAS] [NOQUANT | Q8 | BIN] [EF build-exploration-factor] [SETATTR attributes] [M numlinks]", gVector, kDML, k1, "添加向量", "Add a vector"),
	c("VCARD", "key", gVector, kRead, k1, "元素数", "Number of elements"),
	c("VDIM", "key", gVector, kRead, k1, "向量维度", "Vector dimension"),
	c("VEMB", "key element [RAW]", gVector, kRead, k1, "元素的向量", "Vector of an element"),
	c("VGETATTR", "key element", gVector, kRead, k1, "元素的属性", "Attributes of an element"),
	c("VINFO", "key", gVector, kRead, k1, "向量集合的信息", "Vector set information"),
	c("VISMEMBER", "key element", gVector, kRead, k1, "是否是成员", "Whether an element exists"),
	c("VLINKS", "key element [WITHSCORES]", gVector, kRead, k1, "元素的近邻", "Neighbors of an element"),
	c("VRANDMEMBER", "key [count]", gVector, kRead, k1, "随机取元素", "Random elements"),
	c("VREM", "key element", gVector, kDML, k1, "删除元素", "Remove an element"),
	c("VSETATTR", "key element \"{ JSON obj }\"", gVector, kDML, k1, "设置元素的属性", "Set attributes of an element"),
	c("VSIM", "key ELE | FP32 | VALUES vector_or_element [WITHSCORES] [WITHATTRIBS] [COUNT num] [EF search-exploration-factor] [FILTER expression] [FILTER-EF max-filtering-effort] [TRUTH] [NOTHREAD]", gVector, kRead, k1, "相似度搜索", "Similarity search"),
}

// 命令名 → 命令；带子命令的「容器」命令（CONFIG、CLIENT…）的名字也登记，值为 nil。
var (
	commands   = map[string]*Command{}
	containers = map[string]bool{}
)

func init() {
	for i := range commandList {
		cm := &commandList[i]
		if _, dup := commands[cm.Name]; dup {
			panic("redis: 命令表重复：" + cm.Name)
		}
		commands[cm.Name] = cm
		if parent, _, ok := strings.Cut(cm.Name, " "); ok {
			containers[parent] = true
		}
	}
	sort.Slice(commandList, func(i, j int) bool { return commandList[i].Name < commandList[j].Name })
	// 排序后指针失效，重建索引
	for i := range commandList {
		commands[commandList[i].Name] = &commandList[i]
	}
}

// Commands 全部命令（按名字排序）。
func Commands() []Command { return commandList }

// lookup 按参数找命令：先看「命令 子命令」，再看命令本身。返回命令与它的名字占了几个参数（1 或 2）。
// 容器命令带了未知的子命令（或缺少子命令）时返回 nil。
func lookup(args [][]byte) (*Command, int) {
	if len(args) == 0 {
		return nil, 0
	}
	name := strings.ToUpper(string(args[0]))
	if containers[name] {
		if len(args) >= 2 {
			if cm := commands[name+" "+strings.ToUpper(string(args[1]))]; cm != nil {
				return cm, 2
			}
		}
		// COMMAND 不带子命令是合法的
		if cm := commands[name]; cm != nil && len(args) == 1 {
			return cm, 1
		}
		return nil, 1
	}
	return commands[name], 1
}
