package redis

import (
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

type classCase struct {
	stmt      string
	kind      sqlclass.Kind
	keyword   string
	tables    string // 逗号分隔的引用；库不为空时写成 库/键
	complete  bool
	forbidden bool
	confirm   bool
	dangerous bool
}

func refsText(info sqlclass.Info) string {
	var parts []string
	for _, t := range info.Tables {
		if t.Database != "" {
			parts = append(parts, t.Database+"/"+t.Table)
		} else {
			parts = append(parts, t.Table)
		}
	}
	return strings.Join(parts, ",")
}

func TestClassify(t *testing.T) {
	R, W, A, X, S, O, D := sqlclass.Read, sqlclass.DML, sqlclass.Admin, sqlclass.Tx, sqlclass.Session, sqlclass.Other, sqlclass.DDL
	cases := []classCase{
		// 读
		{stmt: "GET user:1", kind: R, keyword: "GET", tables: "user:1", complete: true},
		{stmt: "get user:1", kind: R, keyword: "GET", tables: "user:1", complete: true},
		{stmt: "MGET a b c", kind: R, keyword: "MGET", tables: "a,b,c", complete: true},
		{stmt: "HGETALL \"my hash\"", kind: R, keyword: "HGETALL", tables: "my hash", complete: true},
		{stmt: "HGET h f", kind: R, keyword: "HGET", tables: "h", complete: true},
		{stmt: "LRANGE l 0 -1", kind: R, keyword: "LRANGE", tables: "l", complete: true},
		{stmt: "ZRANGE z 0 10 WITHSCORES", kind: R, keyword: "ZRANGE", tables: "z", complete: true},
		{stmt: "XRANGE s - +", kind: R, keyword: "XRANGE", tables: "s", complete: true},
		{stmt: "XREAD COUNT 10 STREAMS s1 s2 0 0", kind: R, keyword: "XREAD", tables: "s1,s2", complete: true},
		{stmt: "XREAD BLOCK 0 STREAMS s1 $", kind: R, keyword: "XREAD", tables: "s1", complete: true},
		{stmt: "XREAD STREAMS s1 s2 0", kind: R, keyword: "XREAD", complete: false},
		{stmt: "XINFO STREAM s", kind: R, keyword: "XINFO STREAM", tables: "s", complete: true},
		{stmt: "xinfo groups s", kind: R, keyword: "XINFO GROUPS", tables: "s", complete: true},
		{stmt: "TYPE k", kind: R, keyword: "TYPE", tables: "k", complete: true},
		{stmt: "TTL k", kind: R, keyword: "TTL", tables: "k", complete: true},
		{stmt: "EXISTS a b", kind: R, keyword: "EXISTS", tables: "a,b", complete: true},
		{stmt: "SCAN 0 MATCH user:* COUNT 100", kind: R, keyword: "SCAN", complete: false},
		{stmt: "HSCAN h 0 MATCH f*", kind: R, keyword: "HSCAN", tables: "h", complete: true},
		{stmt: "DBSIZE", kind: R, keyword: "DBSIZE", complete: true},
		{stmt: "INFO keyspace", kind: R, keyword: "INFO", complete: true},
		{stmt: "PING", kind: R, keyword: "PING", complete: true},
		{stmt: "CONFIG GET maxmemory", kind: R, keyword: "CONFIG GET", complete: true},
		{stmt: "config get *", kind: R, keyword: "CONFIG GET", complete: true},
		{stmt: "CLIENT LIST", kind: R, keyword: "CLIENT LIST", complete: true},
		{stmt: "SLOWLOG GET 10", kind: R, keyword: "SLOWLOG GET", complete: true},
		{stmt: "OBJECT ENCODING k", kind: R, keyword: "OBJECT ENCODING", tables: "k", complete: true},
		{stmt: "MEMORY USAGE k SAMPLES 0", kind: R, keyword: "MEMORY USAGE", tables: "k", complete: true},
		{stmt: "SORT list LIMIT 0 10 ALPHA", kind: R, keyword: "SORT", tables: "list", complete: true},
		{stmt: "SORT list BY nosort GET #", kind: R, keyword: "SORT", tables: "list", complete: true},
		{stmt: "SORT list BY weight_* GET obj_*->name", kind: R, keyword: "SORT", tables: "list", complete: false},
		{stmt: "SORT_RO list", kind: R, keyword: "SORT_RO", tables: "list", complete: true},
		{stmt: "BITFIELD bf GET u8 0 GET i16 8", kind: R, keyword: "BITFIELD", tables: "bf", complete: true},
		{stmt: "GEORADIUS g 15 37 200 km WITHDIST", kind: R, keyword: "GEORADIUS", tables: "g", complete: true},
		{stmt: "ZUNION 2 z1 z2 WITHSCORES", kind: R, keyword: "ZUNION", tables: "z1,z2", complete: true},
		{stmt: "ZUNION 3 z1 z2", kind: R, keyword: "ZUNION", complete: false},
		{stmt: "SINTERCARD 2 s1 s2 LIMIT 5", kind: R, keyword: "SINTERCARD", tables: "s1,s2", complete: true},
		{stmt: "JSON.GET doc $.a", kind: R, keyword: "JSON.GET", tables: "doc", complete: true},
		{stmt: "JSON.MGET d1 d2 $.a", kind: R, keyword: "JSON.MGET", tables: "d1,d2", complete: true},
		{stmt: "JSON.DEBUG MEMORY doc", kind: R, keyword: "JSON.DEBUG MEMORY", tables: "doc", complete: true},
		{stmt: "FT.SEARCH idx hello", kind: R, keyword: "FT.SEARCH", complete: false},
		{stmt: "TS.RANGE ts - +", kind: R, keyword: "TS.RANGE", tables: "ts", complete: true},
		{stmt: "LCS a b", kind: R, keyword: "LCS", tables: "a,b", complete: true},
		{stmt: "RANDOMKEY", kind: R, keyword: "RANDOMKEY", complete: false},
		{stmt: "PUBSUB CHANNELS", kind: R, keyword: "PUBSUB CHANNELS", complete: true},
		{stmt: "COMMAND", kind: R, keyword: "COMMAND", complete: true},
		{stmt: "COMMAND DOCS get", kind: R, keyword: "COMMAND DOCS", complete: true},
		{stmt: "COMMAND GETKEYS SET a b", kind: R, keyword: "COMMAND GETKEYS", complete: true},
		{stmt: "CLUSTER KEYSLOT foo", kind: R, keyword: "CLUSTER KEYSLOT", complete: true},
		{stmt: "CLUSTER GETKEYSINSLOT 1 10", kind: R, keyword: "CLUSTER GETKEYSINSLOT", complete: false},
		{stmt: "ACL LIST", kind: R, keyword: "ACL LIST", complete: true},
		{stmt: "ACL LOG 10", kind: R, keyword: "ACL LOG", complete: true},
		{stmt: "WAIT 1 100", kind: R, keyword: "WAIT", complete: true},
		{stmt: "FUNCTION LIST", kind: R, keyword: "FUNCTION LIST", complete: true},
		{stmt: "SCRIPT EXISTS abc", kind: R, keyword: "SCRIPT EXISTS", complete: true},
		{stmt: "MODULE LIST", kind: R, keyword: "MODULE LIST", complete: true},
		// 写
		{stmt: "SET k v", kind: W, keyword: "SET", tables: "k", complete: true},
		{stmt: "SET k v GET", kind: W, keyword: "SET", tables: "k", complete: true},
		{stmt: "MSET a 1 b 2", kind: W, keyword: "MSET", tables: "a,b", complete: true},
		{stmt: "DEL k", kind: W, keyword: "DEL", tables: "k", complete: true},
		{stmt: "DEL a b c", kind: W, keyword: "DEL", tables: "a,b,c", complete: true, dangerous: true},
		{stmt: "UNLINK a", kind: W, keyword: "UNLINK", tables: "a", complete: true},
		{stmt: "HSET h f v f2 v2", kind: W, keyword: "HSET", tables: "h", complete: true},
		{stmt: "LPUSH l a b", kind: W, keyword: "LPUSH", tables: "l", complete: true},
		{stmt: "BLPOP l1 l2 5", kind: W, keyword: "BLPOP", tables: "l1,l2", complete: true},
		{stmt: "BLMPOP 5 2 l1 l2 LEFT", kind: W, keyword: "BLMPOP", tables: "l1,l2", complete: true},
		{stmt: "LMOVE a b LEFT RIGHT", kind: W, keyword: "LMOVE", tables: "a,b", complete: true},
		{stmt: "ZUNIONSTORE out 2 z1 z2", kind: W, keyword: "ZUNIONSTORE", tables: "out,z1,z2", complete: true},
		{stmt: "ZDIFFSTORE out 1 z1", kind: W, keyword: "ZDIFFSTORE", tables: "out,z1", complete: true},
		{stmt: "BITOP AND dest a b", kind: W, keyword: "BITOP", tables: "dest,a,b", complete: true},
		{stmt: "BITFIELD bf SET u8 0 255", kind: W, keyword: "BITFIELD", tables: "bf", complete: true},
		{stmt: "SORT list STORE out", kind: W, keyword: "SORT", tables: "list,out", complete: true},
		{stmt: "GEORADIUS g 15 37 200 km STORE out", kind: W, keyword: "GEORADIUS", tables: "g,out", complete: true},
		{stmt: "XADD s * f v", kind: W, keyword: "XADD", tables: "s", complete: true},
		{stmt: "XREADGROUP GROUP g c STREAMS s >", kind: W, keyword: "XREADGROUP", tables: "s", complete: true},
		{stmt: "XGROUP CREATE s g $ MKSTREAM", kind: W, keyword: "XGROUP CREATE", tables: "s", complete: true},
		{stmt: "XGROUP DESTROY s g", kind: W, keyword: "XGROUP DESTROY", tables: "s", complete: true, dangerous: true},
		{stmt: "EXPIRE k 10", kind: W, keyword: "EXPIRE", tables: "k", complete: true},
		{stmt: "RENAME a b", kind: W, keyword: "RENAME", tables: "a,b", complete: true},
		{stmt: "COPY a b", kind: W, keyword: "COPY", tables: "a,b", complete: true},
		{stmt: "COPY a b DB 3 REPLACE", kind: W, keyword: "COPY", tables: "a,3/b", complete: true},
		{stmt: "MOVE a 2", kind: W, keyword: "MOVE", tables: "a,2/a", complete: true},
		{stmt: "RESTORE k 0 payload", kind: W, keyword: "RESTORE", tables: "k", complete: true},
		{stmt: "RESTORE k 0 payload REPLACE", kind: W, keyword: "RESTORE", tables: "k", complete: true, dangerous: true},
		{stmt: "PUBLISH ch hello", kind: W, keyword: "PUBLISH", complete: true},
		{stmt: "JSON.SET doc $ '{\"a\":1}'", kind: W, keyword: "JSON.SET", tables: "doc", complete: true},
		{stmt: "JSON.MSET d1 $ 1 d2 $ 2", kind: W, keyword: "JSON.MSET", tables: "d1,d2", complete: true},
		{stmt: "TS.MADD a 1 1 b 1 2", kind: W, keyword: "TS.MADD", tables: "a,b", complete: true},
		{stmt: "SET \"\\xff\\x00\" v", kind: W, keyword: "SET", tables: `"\xff\x00"`, complete: true},
		{stmt: "SET", kind: W, keyword: "SET", complete: false},
		// 危险与必须确认
		{stmt: "FLUSHDB", kind: W, keyword: "FLUSHDB", complete: false, confirm: true, dangerous: true},
		{stmt: "flushall async", kind: W, keyword: "FLUSHALL", complete: false, confirm: true, dangerous: true},
		{stmt: "SWAPDB 0 1", kind: W, keyword: "SWAPDB", complete: false, confirm: true, dangerous: true},
		{stmt: "CONFIG SET maxmemory 1gb", kind: A, keyword: "CONFIG SET", complete: true, confirm: true, dangerous: true},
		{stmt: "CONFIG REWRITE", kind: A, keyword: "CONFIG REWRITE", complete: true, confirm: true, dangerous: true},
		{stmt: "CLIENT KILL ID 5", kind: A, keyword: "CLIENT KILL", complete: true, confirm: true, dangerous: true},
		{stmt: "CLIENT PAUSE 1000", kind: A, keyword: "CLIENT PAUSE", complete: true, confirm: true, dangerous: true},
		{stmt: "SAVE", kind: A, keyword: "SAVE", complete: true, confirm: true, dangerous: true},
		{stmt: "SCRIPT KILL", kind: A, keyword: "SCRIPT KILL", complete: true, confirm: true, dangerous: true},
		{stmt: "ACL DELUSER bob", kind: A, keyword: "ACL DELUSER", complete: true, confirm: true, dangerous: true},
		{stmt: "ACL SETUSER bob on >pw ~* +@all", kind: A, keyword: "ACL SETUSER", complete: true, dangerous: true},
		{stmt: "ACL LOG RESET", kind: A, keyword: "ACL LOG", complete: true},
		{stmt: "FT.DROPINDEX idx DD", kind: D, keyword: "FT.DROPINDEX", complete: false, confirm: true, dangerous: true},
		{stmt: "FT.DROPINDEX idx", kind: D, keyword: "FT.DROPINDEX", complete: false, dangerous: true},
		{stmt: "SLOWLOG RESET", kind: A, keyword: "SLOWLOG RESET", complete: true},
		{stmt: "BGSAVE", kind: A, keyword: "BGSAVE", complete: true},
		// 一律禁止
		{stmt: "KEYS *", kind: R, keyword: "KEYS", complete: false, forbidden: true},
		{stmt: "SHUTDOWN NOSAVE", kind: A, keyword: "SHUTDOWN", complete: true, forbidden: true},
		{stmt: "DEBUG SLEEP 10", kind: A, keyword: "DEBUG", complete: true, forbidden: true},
		{stmt: "debug object k", kind: A, keyword: "DEBUG", complete: true, forbidden: true},
		{stmt: "MODULE LOAD /tmp/x.so", kind: A, keyword: "MODULE LOAD", complete: true, forbidden: true},
		{stmt: "EVAL \"return 1\" 0", kind: W, keyword: "EVAL", complete: false, forbidden: true},
		{stmt: "EVALSHA abc 0", kind: W, keyword: "EVALSHA", complete: false, forbidden: true},
		{stmt: "EVAL_RO \"return 1\" 0", kind: W, keyword: "EVAL_RO", complete: false, forbidden: true},
		{stmt: "FCALL f 0", kind: W, keyword: "FCALL", complete: false, forbidden: true},
		{stmt: "SCRIPT LOAD \"return 1\"", kind: A, keyword: "SCRIPT LOAD", complete: true, forbidden: true},
		{stmt: "SCRIPT FLUSH", kind: A, keyword: "SCRIPT FLUSH", complete: true, forbidden: true},
		{stmt: "FUNCTION LOAD code", kind: A, keyword: "FUNCTION LOAD", complete: true, forbidden: true},
		{stmt: "FUNCTION DELETE lib", kind: A, keyword: "FUNCTION DELETE", complete: true, forbidden: true},
		{stmt: "MONITOR", kind: R, keyword: "MONITOR", complete: true, forbidden: true},
		{stmt: "SUBSCRIBE ch", kind: R, keyword: "SUBSCRIBE", complete: true, forbidden: true},
		{stmt: "PSUBSCRIBE ch*", kind: R, keyword: "PSUBSCRIBE", complete: true, forbidden: true},
		{stmt: "SSUBSCRIBE ch", kind: R, keyword: "SSUBSCRIBE", complete: true, forbidden: true},
		{stmt: "MIGRATE 10.0.0.1 6379 k 0 1000", kind: W, keyword: "MIGRATE", complete: false, forbidden: true},
		{stmt: "REPLICAOF 10.0.0.1 6379", kind: A, keyword: "REPLICAOF", complete: true, forbidden: true},
		{stmt: "SLAVEOF NO ONE", kind: A, keyword: "SLAVEOF", complete: true, forbidden: true},
		{stmt: "FAILOVER", kind: A, keyword: "FAILOVER", complete: true, forbidden: true},
		{stmt: "SYNC", kind: A, keyword: "SYNC", complete: true, forbidden: true},
		{stmt: "PSYNC ? -1", kind: A, keyword: "PSYNC", complete: true, forbidden: true},
		{stmt: "CLUSTER MEET 1.2.3.4 6379", kind: A, keyword: "CLUSTER MEET", complete: true, forbidden: true},
		{stmt: "CLUSTER RESET HARD", kind: A, keyword: "CLUSTER RESET", complete: true, forbidden: true},
		{stmt: "CONFIG SET dir /tmp", kind: A, keyword: "CONFIG SET", complete: true, forbidden: true, confirm: true, dangerous: true},
		{stmt: "CONFIG SET maxmemory 1gb dbfilename x.rdb", kind: A, keyword: "CONFIG SET", complete: true, forbidden: true, confirm: true, dangerous: true},
		{stmt: "AUTH secret", kind: S, keyword: "AUTH", complete: true, forbidden: true},
		{stmt: "HELLO 3", kind: S, keyword: "HELLO", complete: true, forbidden: true},
		{stmt: "RESET", kind: S, keyword: "RESET", complete: true, forbidden: true},
		{stmt: "QUIT", kind: S, keyword: "QUIT", complete: true, forbidden: true},
		{stmt: "CLIENT REPLY OFF", kind: S, keyword: "CLIENT REPLY", complete: true, forbidden: true},
		{stmt: "CLIENT TRACKING ON", kind: S, keyword: "CLIENT TRACKING", complete: true, forbidden: true},
		{stmt: "READONLY", kind: S, keyword: "READONLY", complete: true, forbidden: true},
		// 事务与会话
		{stmt: "MULTI", kind: X, keyword: "MULTI", complete: true},
		{stmt: "EXEC", kind: X, keyword: "EXEC", complete: true},
		{stmt: "DISCARD", kind: X, keyword: "DISCARD", complete: true},
		{stmt: "BEGIN", kind: X, keyword: "BEGIN", complete: true},
		{stmt: "COMMIT", kind: X, keyword: "COMMIT", complete: true},
		{stmt: "ROLLBACK", kind: X, keyword: "ROLLBACK", complete: true},
		{stmt: "WATCH a b", kind: X, keyword: "WATCH", tables: "a,b", complete: true},
		{stmt: "SELECT 3", kind: S, keyword: "USE", complete: true},
		{stmt: "CLIENT SETNAME x", kind: S, keyword: "CLIENT SETNAME", complete: true},
		// 无法判断
		{stmt: "FOO bar", kind: O, keyword: "FOO", complete: false},
		{stmt: "CONFIG BOGUS", kind: O, keyword: "CONFIG BOGUS", complete: false},
		{stmt: "CONFIG", kind: O, keyword: "CONFIG", complete: false},
		{stmt: "SET \"unterminated", kind: O, keyword: "SET", complete: false},
	}
	for _, c := range cases {
		info := sqlclass.ClassifyLang(Language, c.stmt)
		if info.Kind != c.kind || info.Keyword != c.keyword || refsText(info) != c.tables || info.TablesComplete != c.complete ||
			(info.Forbidden != "") != c.forbidden || (info.Confirm != "") != c.confirm || (info.Dangerous != "") != c.dangerous {
			t.Errorf("%q：得到 kind=%s keyword=%s tables=%q complete=%v forbidden=%q confirm=%q dangerous=%q",
				c.stmt, info.Kind, info.Keyword, refsText(info), info.TablesComplete, info.Forbidden, info.Confirm, info.Dangerous)
		}
		if info.Kind == sqlclass.Read && !info.ReturnsRows {
			t.Errorf("%q：只读命令应返回行", c.stmt)
		}
	}
	// 只读会话放行的：读、事务、SELECT；拒绝的：写、管理、其他会话命令、未知命令
	for stmt, ok := range map[string]bool{"GET a": true, "MULTI": true, "EXEC": true, "SELECT 1": true, "WATCH a": true, "SET a 1": false,
		"CLIENT SETNAME x": false, "CONFIG SET a b": false, "FOO": false, "FLUSHDB": false, "PUBLISH a b": false} {
		if got := sqlclass.ClassifyLang(Language, stmt).ReadOnlyOK(); got != ok {
			t.Errorf("%q 在只读会话里应为 %v", stmt, ok)
		}
	}
}

func TestSplitRegistered(t *testing.T) {
	got := sqlsplit.SplitLang(Language, "SET a \"x\ny\"\n# 注释\nGET a\nHSET h f \\\n v")
	if len(got) != 3 || got[0].Text != "SET a \"x\ny\"" || got[1].Text != "GET a" || got[1].StartLine != 4 || got[2].Text != "HSET h f \\\n v" {
		t.Fatalf("切分不对：%+v", got)
	}
	if !sqlsplit.Registered(Language) || !sqlclass.Registered(Language) {
		t.Fatal("语言没有注册")
	}
}
