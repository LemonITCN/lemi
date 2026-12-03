package redis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 命令文本（docs/drivers/redis.md §13.6）：每个键还原成 DEL + 按类型的写命令 + PEXPIRE，redis-cli 也能直接执行；
// 还原只执行白名单里的命令。

// CommandsFormat 命令文本的格式名（写在第一行注释里）。
const CommandsFormat = "lemiredis-commands/1"

// chunk 一条命令最多带的元素个数（大集合拆成多条）。
const chunk = 500

func quoteKey(k []byte) string { return rsyntax.EncodeKey(k) }

func b(s string) []byte { return []byte(s) }

// rebuildCommands 按类型重建一个键的命令（不含 TTL）。target 决定能用哪些选项；warns 是不能完整重建的部分。
func rebuildCommands(key []byte, v *Value, jsonText string, target SourceInfo) (cmds [][][]byte, warns []string) {
	cmds = append(cmds, [][]byte{b("DEL"), key})
	add := func(head [][]byte, items [][]byte, per int) {
		for len(items) > 0 {
			n := min(len(items), chunk*per)
			cmd := append(append([][]byte{}, head...), items[:n]...)
			cmds = append(cmds, cmd)
			items = items[n:]
		}
	}
	switch v.Type {
	case "string":
		cmds = append(cmds, [][]byte{b("SET"), key, v.Str})
	case "list":
		add([][]byte{b("RPUSH"), key}, v.List, 1)
	case "set":
		add([][]byte{b("SADD"), key}, v.Set, 1)
	case "zset":
		var items [][]byte
		for _, m := range v.ZSet {
			items = append(items, b(scoreText(m.Score)), m.Member)
		}
		add([][]byte{b("ZADD"), key}, items, 2)
	case "hash":
		var items [][]byte
		byExpire := map[int64][][]byte{}
		for _, f := range v.Hash {
			items = append(items, f.Field, f.Value)
			if f.ExpireAt > 0 {
				byExpire[f.ExpireAt] = append(byExpire[f.ExpireAt], f.Field)
			}
		}
		add([][]byte{b("HSET"), key}, items, 2)
		if len(byExpire) > 0 {
			if !target.AtLeast(7, 4) {
				warns = append(warns, "目标服务器不支持 hash 字段的过期时间（Redis 7.4+），字段过期时间没有还原")
				break
			}
			times := make([]int64, 0, len(byExpire))
			for t := range byExpire {
				times = append(times, t)
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			for _, t := range times {
				fs := byExpire[t]
				cmd := [][]byte{b("HPEXPIREAT"), key, b(strconv.FormatInt(t, 10)), b("FIELDS"), b(strconv.Itoa(len(fs)))}
				cmds = append(cmds, append(cmd, fs...))
			}
		}
	case "stream":
		s := v.Stream
		for _, e := range s.Entries {
			cmd := [][]byte{b("XADD"), key, b(e.ID.String())}
			for _, f := range e.Fields {
				cmd = append(cmd, f[0], f[1])
			}
			cmds = append(cmds, cmd)
		}
		last := s.LastID
		zero := last == (StreamID{}) && s.EntriesAdded == 0 && s.MaxDeletedID == (StreamID{})
		switch {
		case len(s.Entries) == 0 && zero:
			// 从没写过消息的空流（XGROUP CREATE … MKSTREAM 建出来的）：借一个临时消费组建流再删掉，最后 ID 保持 0-0
			cmds = append(cmds, [][]byte{b("XGROUP"), b("CREATE"), key, b(restoreGroup), b("0"), b("MKSTREAM")},
				[][]byte{b("XGROUP"), b("DESTROY"), key, b(restoreGroup)})
		case len(s.Entries) == 0:
			// 消息都删光了的流：加一条再立刻裁掉，留下流本身与最后 ID
			id := last
			if id == (StreamID{}) {
				id = StreamID{0, 1}
				last = id
			}
			cmds = append(cmds, [][]byte{b("XADD"), key, b("MAXLEN"), b("0"), b(id.String()), b("_"), b("_")})
		}
		if !zero {
			setid := [][]byte{b("XSETID"), key, b(last.String())}
			if s.HasMeta && target.AtLeast(7, 0) {
				added := s.EntriesAdded
				if added < uint64(len(s.Entries)) {
					added = uint64(len(s.Entries))
				}
				setid = append(setid, b("ENTRIESADDED"), b(strconv.FormatUint(added, 10)), b("MAXDELETEDID"), b(s.MaxDeletedID.String()))
			}
			cmds = append(cmds, setid)
		}
		pending := 0
		for _, g := range s.Groups {
			create := [][]byte{b("XGROUP"), b("CREATE"), key, g.Name, b(g.LastID.String())}
			if g.EntriesRead >= 0 && target.AtLeast(7, 0) {
				create = append(create, b("ENTRIESREAD"), b(strconv.FormatInt(g.EntriesRead, 10)))
			}
			cmds = append(cmds, create)
			if target.AtLeast(6, 2) {
				for _, c := range g.Consumers {
					cmds = append(cmds, [][]byte{b("XGROUP"), b("CREATECONSUMER"), key, g.Name, c.Name})
				}
			}
			pending += len(g.PEL) + len(g.Nacked)
		}
		if pending > 0 {
			warns = append(warns, "流的消费组里待确认的消息（PEL）不能按类型重建，已跳过")
		}
		// 8.6+ 的流带幂等写入（IDMP）设置：照原值写回；跟踪中的生产者记录不还原
		if s.IdmpDuration != 0 || s.IdmpMaxSize != 0 {
			xcfg := [][]byte{b("XCFGSET"), key, b("IDMP-DURATION"), b(strconv.FormatUint(s.IdmpDuration, 10)),
				b("IDMP-MAXSIZE"), b(strconv.FormatUint(s.IdmpMaxSize, 10))}
			if x, w := adaptCommand(xcfg, target); x != nil {
				cmds = append(cmds, x)
			} else if w != "" {
				warns = append(warns, w)
			}
		}
	case "module":
		cmds = append(cmds, [][]byte{b("JSON.SET"), key, b("$"), b(jsonText)})
	}
	return cmds, warns
}

// WriteCommands 把逻辑库导出成命令文本。
func WriteCommands(ctx context.Context, ks Keyspace, w io.Writer, opt ExportOptions) (*SourceInfo, []DBSummary, []string, error) {
	src, err := ks.KeyspaceSource(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	src.RDBVersion = rdbVersionOf(src)
	bw := bufio.NewWriterSize(w, 1<<20)
	fmt.Fprintf(bw, "# Lemi Redis 命令导出（%s）\n# 来源：%s %s %s，%s\n", CommandsFormat, src.Product, src.Version, src.Mode,
		time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	var out []DBSummary
	var total int64
	warnSet := map[string]bool{}
	var warns []string
	line := func(args [][]byte) {
		bw.WriteString(rsyntax.Command(args...))
		bw.WriteByte('\n')
	}
	for _, db := range opt.Databases {
		line([][]byte{b("SELECT"), b(strconv.Itoa(db))})
		var sum SumHash
		err := newKeyScanner().each(ctx, ks, db, func(batch []keyItem) error {
			for _, it := range batch {
				sum.Add(it.Key, KeyDigest(it.Dump, it.JSON, it.TTL > 0))
				v, err := DecodeDump(it.Dump)
				if err != nil || (v.Type == "module" && (v.Module != "ReJSON-RL" || it.JSON == "")) {
					// 解码不了或其他模块类型：原样写 RESTORE（redis-cli 也能执行）
					ttl := int64(0)
					if it.TTL > 0 {
						ttl = it.TTL
					}
					line([][]byte{b("RESTORE"), it.Key, b(strconv.FormatInt(ttl, 10)), it.Dump, b("REPLACE")})
					continue
				}
				cmds, ws := rebuildCommands(it.Key, v, it.JSON, src)
				for _, c := range cmds {
					line(c)
				}
				for _, wmsg := range ws {
					if !warnSet[wmsg] {
						warnSet[wmsg] = true
						warns = append(warns, wmsg)
						fmt.Fprintf(bw, "# %s\n", wmsg)
					}
				}
				if it.TTL > 0 {
					line([][]byte{b("PEXPIRE"), it.Key, b(strconv.FormatInt(it.TTL, 10))})
				}
			}
			if opt.Progress != nil {
				opt.Progress(db, sum.Count())
			}
			return nil
		})
		if err != nil {
			return nil, nil, nil, err
		}
		fmt.Fprintf(bw, "# end db %d keys=%d hash=%s\n", db, sum.Count(), sum.Hex())
		out = append(out, DBSummary{DB: db, Keys: sum.Count(), Hash: sum.Hex()})
		total += sum.Count()
		if opt.DBDone != nil {
			opt.DBDone(db)
		}
	}
	fmt.Fprintf(bw, "# done %d\n", total)
	return &src, out, warns, bw.Flush()
}

// allowedCommands 命令文本还原时允许执行的命令（防止被篡改的备份文件执行任意命令）。
var allowedCommands = map[string]bool{
	"SELECT": true, "DEL": true, "UNLINK": true, "SET": true, "HSET": true, "RPUSH": true, "SADD": true, "ZADD": true, "XADD": true,
	"XSETID": true, "JSON.SET": true, "PEXPIRE": true, "PEXPIREAT": true, "EXPIRE": true, "HPEXPIRE": true, "HPEXPIREAT": true, "RESTORE": true,
	"XGROUP CREATE": true, "XGROUP CREATECONSUMER": true, "XGROUP DESTROY": true, "XCFGSET": true,
}

// restoreGroup 重建从没写过消息的空流时借用的临时消费组（建完即删）。
const restoreGroup = "__lemi_restore__"

// adaptCommand 按目标服务器的版本去掉它不认识的选项；返回 nil 表示跳过这条（并给出提醒）。
func adaptCommand(args [][]byte, target SourceInfo) ([][]byte, string) {
	name := strings.ToUpper(string(args[0]))
	strip := func(opts ...string) [][]byte {
		out := [][]byte{}
		for i := 0; i < len(args); i++ {
			drop := false
			for _, o := range opts {
				if strings.EqualFold(string(args[i]), o) && i+1 < len(args) {
					drop = true
				}
			}
			if drop {
				i++
				continue
			}
			out = append(out, args[i])
		}
		return out
	}
	switch {
	case name == "XSETID" && !target.AtLeast(7, 0):
		return strip("ENTRIESADDED", "MAXDELETEDID"), ""
	case name == "XGROUP" && len(args) > 1 && strings.EqualFold(string(args[1]), "CREATE") && !target.AtLeast(7, 0):
		return strip("ENTRIESREAD"), ""
	case name == "XGROUP" && len(args) > 1 && strings.EqualFold(string(args[1]), "CREATECONSUMER") && !target.AtLeast(6, 2):
		return nil, "目标服务器不支持 XGROUP CREATECONSUMER（Redis 6.2+），没有预先建立消费者"
	case (name == "HPEXPIRE" || name == "HPEXPIREAT") && !target.AtLeast(7, 4):
		return nil, "目标服务器不支持 hash 字段的过期时间（Redis 7.4+），字段过期时间没有还原"
	case name == "XCFGSET" && !target.AtLeast(8, 6):
		// 默认值（100/100）的设置在老版本上本来就没有意义，不提醒
		if len(args) == 6 && string(args[3]) == "100" && string(args[5]) == "100" {
			return nil, ""
		}
		return nil, "目标服务器不支持流的幂等写入设置（XCFGSET，Redis 8.6+），没有还原"
	}
	return args, ""
}

// RestoreCommands 读命令文本还原到 ks：逐行解析，只执行白名单命令，SELECT 按库名映射改写，100 条一批流水线执行；
// RESTORE 因为版本不兼容失败时解码后按类型重建。
func RestoreCommands(ctx context.Context, ks Keyspace, r io.Reader, opt RestoreOptions) (*RestoreResult, error) {
	if !ks.KeyspaceWritable() {
		return nil, errors.New("目标连接是只读的")
	}
	target, err := ks.KeyspaceSource(ctx)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(r, 1<<20)
	res := &RestoreResult{}
	var cl goredis.UniversalClient
	src, dst := -1, -1
	type queued struct {
		args [][]byte
		cmd  *goredis.Cmd
		line int
	}
	var batch []queued
	keysSeen := map[string]bool{}
	failedKeys := map[string]bool{}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if cl == nil {
			return errors.New("备份文件损坏：缺少 SELECT")
		}
		_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
			for i := range batch {
				args := make([]any, len(batch[i].args))
				for j, a := range batch[i].args {
					args[j] = a
				}
				batch[i].cmd = p.Do(ctx, args...)
			}
			return nil
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, q := range batch {
			err := q.cmd.Err()
			if err != nil && errors.Is(err, goredis.Nil) {
				err = nil
			}
			name := strings.ToUpper(string(q.args[0]))
			if err != nil && name == "RESTORE" && isVersionErr(err) && len(q.args) >= 4 {
				ttl, _ := strconv.ParseInt(string(q.args[2]), 10, 64)
				ea := int64(0)
				rec := &record{Dump: q.args[3], TTL: &ttl, ExpireAt: &ea}
				k := string(q.args[1])
				rec.Key = &k
				if err = rebuild(ctx, cl, rec, target, false, res); err == nil {
					res.Rebuilt++
				}
			}
			if err != nil {
				key := q.args[1]
				if name == "XGROUP" {
					key = q.args[2]
				}
				if !failedKeys[string(key)] {
					failedKeys[string(key)] = true
					res.fail(key, fmt.Errorf("第 %d 行：%w", q.line, err))
				}
			}
		}
		batch = batch[:0]
		return nil
	}
	endSection := func() error {
		if err := flush(); err != nil {
			return err
		}
		if src >= 0 && opt.OnDBEnd != nil {
			if err := opt.OnDBEnd(src, dst); err != nil {
				return err
			}
		}
		src = -1
		return nil
	}
	lineNo := 0
	done := false
	for {
		text, rerr := br.ReadString('\n')
		if rerr != nil && rerr != io.EOF {
			return res, rerr
		}
		if text != "" {
			lineNo++
		}
		t := strings.TrimSpace(text)
		switch {
		case t == "":
		case strings.HasPrefix(t, "#"):
			if strings.HasPrefix(t, "# done ") {
				if err := endSection(); err != nil {
					return res, err
				}
				done = true
			}
		default:
			args, err := rsyntax.Parse(t)
			if err != nil || len(args) == 0 {
				return res, fmt.Errorf("备份文件第 %d 行无法解析", lineNo)
			}
			name := strings.ToUpper(string(args[0]))
			full := name
			if name == "XGROUP" && len(args) > 1 {
				full += " " + strings.ToUpper(string(args[1]))
			}
			if !allowedCommands[full] {
				return res, fmt.Errorf("备份文件第 %d 行的命令 %s 不在还原允许的范围内，已停止", lineNo, full)
			}
			// 参数个数不够的行（含篡改的）直接拒绝；XGROUP DESTROY 只许删还原时借用的临时消费组
			if len(args) < 2 || (name == "XGROUP" && len(args) < 4) || (name == "RESTORE" && len(args) < 4) ||
				(full == "XGROUP DESTROY" && string(args[3]) != restoreGroup) {
				return res, fmt.Errorf("备份文件第 %d 行的 %s 参数不对，已停止", lineNo, full)
			}
			if name == "SELECT" {
				if err := endSection(); err != nil {
					return res, err
				}
				n, err := strconv.Atoi(string(args[1]))
				if err != nil || len(args) != 2 {
					return res, fmt.Errorf("备份文件第 %d 行的 SELECT 不对", lineNo)
				}
				src, dst = n, mapDB(opt.Mapping, n)
				if cl, err = ks.KeyspaceClient(ctx, dst); err != nil {
					return res, err
				}
				keysSeen = map[string]bool{}
				if opt.OnDB != nil {
					if err := opt.OnDB(src, dst); err != nil {
						return res, err
					}
				}
				break
			}
			args, warn := adaptCommand(args, target)
			if warn != "" {
				res.warn(warn)
			}
			if args == nil {
				break
			}
			key := args[1]
			if name == "XGROUP" {
				key = args[2]
			}
			if (name == "DEL" || name == "RESTORE") && !keysSeen[string(key)] {
				keysSeen[string(key)] = true
				res.Keys++
				if opt.OnKey != nil {
					if err := opt.OnKey(dst, key); err != nil {
						return res, err
					}
				}
				if opt.Progress != nil && res.Keys%1000 == 0 {
					opt.Progress(res.Keys)
				}
			}
			batch = append(batch, queued{args: args, line: lineNo})
			if len(batch) >= 100 {
				if err := flush(); err != nil {
					return res, err
				}
			}
		}
		if rerr == io.EOF {
			break
		}
	}
	if err := endSection(); err != nil {
		return res, err
	}
	if !done {
		return res, errors.New("备份文件不完整（缺少结尾的 # done），可能在上传或下载时被截断")
	}
	res.Restored = max(res.Keys-res.Failed-res.Rebuilt, 0)
	if opt.Progress != nil {
		opt.Progress(res.Keys)
	}
	return res, nil
}
