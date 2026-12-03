package redis

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// Language 是 Redis 的查询语言名（Info.QueryLanguage）。
const Language = "redis"

func init() {
	sqlsplit.RegisterLanguage(Language, splitStatements)
	sqlclass.RegisterLanguage(Language, sqlclass.Language{Classify: Classify})
}

// splitStatements 按行切分（docs/drivers/redis.md §6.1），与前端 src/drivers/redis/syntax.ts 同一规则。
func splitStatements(text string) []sqlsplit.Statement {
	list := rsyntax.Split(text)
	out := make([]sqlsplit.Statement, len(list))
	for i, s := range list {
		out[i] = sqlsplit.Statement{Text: s.Text, StartLine: s.StartLine, StartOffset: int64(s.StartOffset), EndOffset: int64(s.EndOffset), Terminated: s.Terminated}
	}
	return out
}

// configFileParams CONFIG SET 不能改的参数：会让服务器在任意位置读写文件。
var configFileParams = map[string]bool{
	"dir": true, "dbfilename": true, "logfile": true, "appendfilename": true, "appenddirname": true, "unixsocket": true,
	"pidfile": true, "aclfile": true, "include": true, "loadmodule": true, "rename-command": true, "enable-protected-configs": true,
	"enable-debug-command": true, "enable-module-command": true, "tls-cert-file": true, "tls-key-file": true, "tls-ca-cert-file": true,
	"tls-ca-cert-dir": true, "tls-client-cert-file": true, "tls-client-key-file": true, "tls-dh-params-file": true, "cluster-config-file": true,
	"syslog-ident": true,
}

// kindOf 命令表的类别 → sqlclass.Kind。
func kindOf(k string) sqlclass.Kind {
	switch k {
	case kRead:
		return sqlclass.Read
	case kDML:
		return sqlclass.DML
	case kDDL:
		return sqlclass.DDL
	case kAdmin:
		return sqlclass.Admin
	case kTx:
		return sqlclass.Tx
	case kSession:
		return sqlclass.Session
	}
	return sqlclass.Other
}

func upper(b []byte) string { return strings.ToUpper(string(b)) }

// Classify 对一条 Redis 命令分类（docs/drivers/redis.md §6.3、§6.4）。解析失败或命令表里没有的命令按「无法判断」处理：
// Kind=Other（按写处理）、TablesComplete=false。
func Classify(stmt string) sqlclass.Info {
	args, err := rsyntax.Parse(stmt)
	if err != nil || len(args) == 0 {
		return sqlclass.Info{Kind: sqlclass.Other, Keyword: firstWord(stmt)}
	}
	return classifyArgs(args)
}

func firstWord(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.ToUpper(s)
}

// classifyArgs 按解析好的参数分类。
func classifyArgs(args [][]byte) sqlclass.Info {
	cm, _ := lookup(args)
	if cm == nil {
		kw := upper(args[0])
		if containers[kw] && len(args) >= 2 {
			kw += " " + upper(args[1])
		}
		return sqlclass.Info{Kind: sqlclass.Other, Keyword: kw}
	}
	info := sqlclass.Info{Kind: kindOf(cm.Kind), Keyword: cm.Name, TablesComplete: true}
	switch cm.Danger {
	case dForbidden:
		info.Forbidden = cm.Reason
	case dConfirm:
		info.Confirm, info.Dangerous = cm.Reason, cm.Reason
	case dDangerous:
		info.Dangerous = cm.Reason
	}
	refs, complete := commandKeys(cm, args)
	info.TablesComplete = complete
	for _, r := range refs {
		info.Tables = append(info.Tables, r)
	}
	// 按参数决定的规则
	switch cm.Name {
	case "SELECT":
		info.Keyword = "USE"
	case "BITFIELD":
		info.Kind = sqlclass.Read
		for _, a := range args[2:] {
			if u := upper(a); u == "SET" || u == "INCRBY" {
				info.Kind = sqlclass.DML
				break
			}
		}
	case "SORT", "GEORADIUS", "GEORADIUSBYMEMBER":
		for i := 2; i < len(args); i++ {
			if u := upper(args[i]); u == "STORE" || u == "STOREDIST" {
				info.Kind = sqlclass.DML
			}
		}
	case "CONFIG SET":
		for i := 2; i < len(args); i += 2 {
			p := strings.ToLower(string(args[i]))
			if configFileParams[p] {
				info.Forbidden = "可在服务器上读写任意文件（" + p + "）"
				break
			}
		}
	case "ACL LOG":
		if len(args) >= 3 && upper(args[2]) == "RESET" {
			info.Kind = sqlclass.Admin
		}
	case "DEL", "UNLINK":
		if n := len(args) - 1; n > 1 {
			info.Dangerous = "一次删除 " + strconv.Itoa(n) + " 个键"
		}
	case "RESTORE":
		for _, a := range args[4:] {
			if upper(a) == "REPLACE" {
				info.Dangerous = "覆盖已存在的同名键"
			}
		}
	case "FT.DROPINDEX":
		if len(args) >= 3 && upper(args[2]) == "DD" {
			info.Confirm = "删除全文索引，并删除被它索引的全部键"
			info.Dangerous = info.Confirm
		}
	}
	if info.Kind == sqlclass.Read {
		info.ReturnsRows = true
	}
	return info
}

// commandKeys 取命令引用的键（TableRef.Table 为 §5 编码后的键名，Database 为空表示当前库）。
// complete=false 表示引用无法完整解析（会涉及任意键，或参数不全）。
func commandKeys(cm *Command, args [][]byte) ([]sqlclass.TableRef, bool) {
	ks := cm.keys
	var keys [][]byte
	complete := true
	if ks.first > 0 {
		last := ks.last
		if last < 0 {
			last = len(args) + last
		}
		if ks.first >= len(args) || last >= len(args) || last < ks.first {
			if ks.num == 0 {
				complete = false
			}
		} else {
			step := ks.step
			if step <= 0 {
				step = 1
			}
			for i := ks.first; i <= last; i += step {
				keys = append(keys, args[i])
			}
		}
	}
	if ks.num > 0 {
		if ks.num >= len(args) {
			complete = false
		} else if n, err := strconv.Atoi(string(args[ks.num])); err != nil || n < 0 || ks.num+1+n > len(args) {
			complete = false
		} else {
			keys = append(keys, args[ks.num+1:ks.num+1+n]...)
		}
	}
	refs := make([]sqlclass.TableRef, 0, len(keys)+1)
	add := func(db string, k []byte) {
		refs = append(refs, sqlclass.TableRef{Database: db, Table: rsyntax.EncodeKey(k)})
	}
	switch ks.special {
	case "incomplete":
		complete = false
	case "xread":
		pos := -1
		for i, a := range args {
			if i > 0 && upper(a) == "STREAMS" {
				pos = i
				break
			}
		}
		rest := 0
		if pos > 0 {
			rest = len(args) - pos - 1
		}
		if pos < 0 || rest == 0 || rest%2 != 0 {
			complete = false
		} else {
			keys = append(keys, args[pos+1:pos+1+rest/2]...)
		}
	case "sort":
		if len(args) >= 2 {
			keys = append(keys, args[1])
		} else {
			complete = false
		}
		for i := 2; i < len(args); i++ {
			switch upper(args[i]) {
			case "STORE":
				if i+1 < len(args) {
					keys = append(keys, args[i+1])
					i++
				}
			case "BY":
				if i+1 < len(args) && !strings.EqualFold(string(args[i+1]), "nosort") {
					complete = false
				}
				i++
			case "GET":
				if i+1 < len(args) && !bytes.Equal(args[i+1], []byte("#")) {
					complete = false
				}
				i++
			case "LIMIT":
				i += 2
			}
		}
	case "georadius":
		if len(args) >= 2 {
			keys = append(keys, args[1])
		} else {
			complete = false
		}
		for i := 2; i+1 < len(args); i++ {
			if u := upper(args[i]); u == "STORE" || u == "STOREDIST" {
				keys = append(keys, args[i+1])
				i++
			}
		}
	case "copy":
		if len(args) < 3 {
			complete = false
			break
		}
		add("", args[1])
		db := ""
		for i := 3; i+1 < len(args); i++ {
			if upper(args[i]) == "DB" {
				db = string(args[i+1])
				i++
			}
		}
		add(db, args[2])
		return refs, complete
	case "move":
		if len(args) < 3 {
			return refs, false
		}
		add("", args[1])
		add(string(args[2]), args[1])
		return refs, complete
	}
	for _, k := range keys {
		add("", k)
	}
	return refs, complete
}

// commandFor 解析一条命令：参数、命令表项（可能为 nil）。
func commandFor(stmt string) ([][]byte, *Command, error) {
	args, err := rsyntax.Parse(stmt)
	if err != nil {
		return nil, nil, err
	}
	if len(args) == 0 {
		return nil, nil, rsyntax.ErrEmpty
	}
	cm, _ := lookup(args)
	return args, cm, nil
}
