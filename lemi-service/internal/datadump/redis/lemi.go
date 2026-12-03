package redis

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
	"unicode/utf8"

	goredis "github.com/redis/go-redis/v9"
)

// .lemiredis（docs/drivers/redis.md §13.3）：NDJSON，头部 → 每个逻辑库（db → key… → end）→ done。

// FormatName 文件格式。
const FormatName = "lemiredis/1"

// record 是一行。
type record struct {
	T         string      `json:"t"`
	Format    string      `json:"format,omitempty"`
	CreatedAt int64       `json:"created_at,omitempty"`
	Source    *SourceInfo `json:"source,omitempty"`
	Databases []string    `json:"databases,omitempty"`
	DB        string      `json:"db,omitempty"`
	Key       *string     `json:"key,omitempty"`
	KeyB64    []byte      `json:"key_b64,omitempty"`
	Type      string      `json:"type,omitempty"`
	TTL       *int64      `json:"ttl,omitempty"`
	ExpireAt  *int64      `json:"expire_at,omitempty"`
	Dump      []byte      `json:"dump,omitempty"`
	Size      int         `json:"size,omitempty"`
	JSON      string      `json:"json,omitempty"`
	Keys      *int64      `json:"keys,omitempty"`
	Hash      string      `json:"hash,omitempty"`
}

func (r *record) key() []byte {
	if r.Key != nil {
		return []byte(*r.Key)
	}
	return r.KeyB64
}

// DBSummary 是一个逻辑库的键数与内容哈希（写进备份清单）。
type DBSummary struct {
	DB   int
	Keys int64
	Hash string
}

// ExportOptions 是导出选项。
type ExportOptions struct {
	Databases []int
	// Progress 每批键之后调用（逻辑库、本库已导出的键数）。
	Progress func(db int, keys int64)
	// DBDone 一个逻辑库导出完成。
	DBDone func(db int)
}

func i64(v int64) *int64 { return &v }

// ExportLemi 把逻辑库导出成 .lemiredis。
func ExportLemi(ctx context.Context, ks Keyspace, w io.Writer, opt ExportOptions) (*SourceInfo, []DBSummary, error) {
	src, err := ks.KeyspaceSource(ctx)
	if err != nil {
		return nil, nil, err
	}
	src.RDBVersion = rdbVersionOf(src)
	bw := bufio.NewWriterSize(w, 1<<20)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	names := make([]string, len(opt.Databases))
	for i, db := range opt.Databases {
		names[i] = strconv.Itoa(db)
	}
	if err := enc.Encode(record{T: "header", Format: FormatName, CreatedAt: time.Now().UnixMilli(), Source: &src, Databases: names}); err != nil {
		return nil, nil, err
	}
	var out []DBSummary
	var total int64
	for _, db := range opt.Databases {
		if err := enc.Encode(record{T: "db", DB: strconv.Itoa(db)}); err != nil {
			return nil, nil, err
		}
		var sum SumHash
		err := newKeyScanner().each(ctx, ks, db, func(batch []keyItem) error {
			now := time.Now().UnixMilli()
			for _, it := range batch {
				rec := record{T: "key", Type: it.Type, TTL: i64(it.TTL), ExpireAt: i64(0), Dump: it.Dump, Size: len(it.Dump), JSON: it.JSON}
				if it.TTL > 0 {
					rec.ExpireAt = i64(now + it.TTL)
				}
				if utf8.Valid(it.Key) {
					s := string(it.Key)
					rec.Key = &s
				} else {
					rec.KeyB64 = it.Key
				}
				if err := enc.Encode(rec); err != nil {
					return err
				}
				sum.Add(it.Key, KeyDigest(it.Dump, it.JSON, it.TTL > 0))
			}
			if opt.Progress != nil {
				opt.Progress(db, sum.Count())
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		if err := enc.Encode(record{T: "end", DB: strconv.Itoa(db), Keys: i64(sum.Count()), Hash: sum.Hex()}); err != nil {
			return nil, nil, err
		}
		out = append(out, DBSummary{DB: db, Keys: sum.Count(), Hash: sum.Hex()})
		total += sum.Count()
		if opt.DBDone != nil {
			opt.DBDone(db)
		}
	}
	if err := enc.Encode(record{T: "done", Keys: i64(total)}); err != nil {
		return nil, nil, err
	}
	return &src, out, bw.Flush()
}

// RestoreOptions 是还原选项。
type RestoreOptions struct {
	// Mapping 源逻辑库 → 目标逻辑库（没有的按原号）。
	Mapping map[int]int
	// AbsTTL 按备份时记下的到期时刻还原（已过期的键跳过）；默认按剩余毫秒数重新计时。
	AbsTTL bool
	// OnDB 开始还原一个源逻辑库；OnDBEnd 这个库还原完（lemiredis 的 end 行；命令文本在下一个 SELECT 或文件结尾）。
	OnDB    func(src, dst int) error
	OnDBEnd func(src, dst int) error
	// OnKey 一个键已写进目标（校验用来记下要清理的键）。
	OnKey func(dst int, key []byte) error
	// Progress 已处理的键数。
	Progress func(keys int64)
}

// RestoreResult 是还原结果。
type RestoreResult struct {
	Keys     int64    `json:"keys"`
	Restored int64    `json:"restored"`
	Rebuilt  int64    `json:"rebuilt"`
	Skipped  int64    `json:"skipped"`
	Failed   int64    `json:"failed"`
	Warnings []string `json:"warnings,omitempty"`
	Errors   []string `json:"errors,omitempty"`
}

func (r *RestoreResult) fail(key []byte, err error) {
	r.Failed++
	if len(r.Errors) < 50 {
		r.Errors = append(r.Errors, quoteKey(key)+"："+err.Error())
	}
}

func (r *RestoreResult) warn(msg string) {
	for _, w := range r.Warnings {
		if w == msg {
			return
		}
	}
	if len(r.Warnings) < 50 {
		r.Warnings = append(r.Warnings, msg)
	}
}

// Err 有键没有还原时的错误。
func (r *RestoreResult) Err() error {
	if r.Failed == 0 {
		return nil
	}
	msg := fmt.Sprintf("%d 个键没有还原", r.Failed)
	if len(r.Errors) > 0 {
		msg += "，例如 " + r.Errors[0]
	}
	return errors.New(msg)
}

func mapDB(m map[int]int, src int) int {
	if d, ok := m[src]; ok {
		return d
	}
	return src
}

// pendingKey 是一批 RESTORE 里的一个键。
type pendingKey struct {
	rec *record
	cmd *goredis.Cmd
}

// RestoreLemi 读 .lemiredis 还原到 ks：RESTORE … REPLACE（带 TTL），DUMP 版本不兼容时解码后按类型重建。
func RestoreLemi(ctx context.Context, ks Keyspace, r io.Reader, opt RestoreOptions) (*RestoreResult, error) {
	if !ks.KeyspaceWritable() {
		return nil, errors.New("目标连接是只读的")
	}
	target, err := ks.KeyspaceSource(ctx)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	res := &RestoreResult{}
	var hdr record
	if err := dec.Decode(&hdr); err != nil || hdr.T != "header" {
		return nil, errors.New("不是 Lemi 的 Redis 备份（.lemiredis）")
	}
	if hdr.Format != FormatName {
		return nil, fmt.Errorf("不支持的备份格式 %q", hdr.Format)
	}
	var cl goredis.UniversalClient
	src, dst := -1, -1
	var batch []pendingKey
	batchBytes := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
			for i := range batch {
				rec := batch[i].rec
				args := []any{"RESTORE", rec.key(), "0", rec.Dump, "REPLACE"}
				switch {
				case opt.AbsTTL && *rec.ExpireAt > 0:
					args[2] = strconv.FormatInt(*rec.ExpireAt, 10)
					args = append(args, "ABSTTL")
				case *rec.TTL > 0:
					args[2] = strconv.FormatInt(*rec.TTL, 10)
				}
				batch[i].cmd = p.Do(ctx, args...)
			}
			return nil
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, pk := range batch {
			err := pk.cmd.Err()
			if err != nil && isVersionErr(err) {
				err = rebuild(ctx, cl, pk.rec, target, opt.AbsTTL, res)
				if err == nil {
					res.Rebuilt++
				}
			} else if err == nil {
				res.Restored++
			}
			if err != nil {
				res.fail(pk.rec.key(), err)
				continue
			}
			if opt.OnKey != nil {
				if err := opt.OnKey(dst, pk.rec.key()); err != nil {
					return err
				}
			}
		}
		res.Keys += int64(len(batch))
		if opt.Progress != nil {
			opt.Progress(res.Keys)
		}
		batch, batchBytes = batch[:0], 0
		return nil
	}
	done := false
	for {
		var rec record
		if err := dec.Decode(&rec); err == io.EOF {
			break
		} else if err != nil {
			return res, fmt.Errorf("备份文件损坏：%w", err)
		}
		switch rec.T {
		case "db":
			if err := flush(); err != nil {
				return res, err
			}
			n, err := strconv.Atoi(rec.DB)
			if err != nil {
				return res, errors.New("备份文件损坏：逻辑库号不对")
			}
			src, dst = n, mapDB(opt.Mapping, n)
			if cl, err = ks.KeyspaceClient(ctx, dst); err != nil {
				return res, err
			}
			if opt.OnDB != nil {
				if err := opt.OnDB(src, dst); err != nil {
					return res, err
				}
			}
		case "key":
			if cl == nil || rec.TTL == nil || rec.ExpireAt == nil || len(rec.Dump) == 0 {
				return res, errors.New("备份文件损坏：键记录不完整")
			}
			if opt.AbsTTL && *rec.ExpireAt > 0 && *rec.ExpireAt <= time.Now().UnixMilli() {
				res.Skipped++
				continue
			}
			r := rec
			batch = append(batch, pendingKey{rec: &r})
			batchBytes += len(rec.Dump)
			if len(batch) >= 100 || batchBytes >= 32<<20 {
				if err := flush(); err != nil {
					return res, err
				}
			}
		case "end":
			if err := flush(); err != nil {
				return res, err
			}
			if opt.OnDBEnd != nil && src >= 0 {
				if err := opt.OnDBEnd(src, dst); err != nil {
					return res, err
				}
			}
			src = -1
		case "done":
			if err := flush(); err != nil {
				return res, err
			}
			done = true
		}
	}
	if !done {
		return res, errors.New("备份文件不完整（缺少结尾），可能在上传或下载时被截断")
	}
	return res, nil
}

// rebuild 按类型重建一个键（RESTORE 不兼容时）：解码 DUMP 生成命令，在一个事务里执行。
func rebuild(ctx context.Context, cl goredis.UniversalClient, rec *record, target SourceInfo, absTTL bool, res *RestoreResult) error {
	key := rec.key()
	v, err := DecodeDump(rec.Dump)
	if err != nil {
		return fmt.Errorf("RESTORE 不兼容，DUMP 也无法解码：%w", err)
	}
	if v.Type == "module" {
		if v.Module != "ReJSON-RL" || rec.JSON == "" {
			return fmt.Errorf("模块类型 %s 不能按类型重建（目标服务器需要同样的模块）", v.Module)
		}
	}
	cmds, warns := rebuildCommands(key, v, rec.JSON, target)
	for _, w := range warns {
		res.warn(w)
	}
	switch {
	case absTTL && *rec.ExpireAt > 0:
		cmds = append(cmds, [][]byte{[]byte("PEXPIREAT"), key, []byte(strconv.FormatInt(*rec.ExpireAt, 10))})
	case *rec.TTL > 0:
		cmds = append(cmds, [][]byte{[]byte("PEXPIRE"), key, []byte(strconv.FormatInt(*rec.TTL, 10))})
	}
	return runTx(ctx, cl, cmds)
}

// runTx 在一个事务里执行一个键的全部命令（同一个键，集群里也在同一个槽）。
func runTx(ctx context.Context, cl goredis.UniversalClient, cmds [][][]byte) error {
	results, err := cl.TxPipelined(ctx, func(p goredis.Pipeliner) error {
		for _, c := range cmds {
			args := make([]any, len(c))
			for i, a := range c {
				args[i] = a
			}
			p.Do(ctx, args...)
		}
		return nil
	})
	if err != nil {
		for _, r := range results {
			if r.Err() != nil && !errors.Is(r.Err(), goredis.Nil) {
				return r.Err()
			}
		}
		if !errors.Is(err, goredis.Nil) {
			return err
		}
	}
	return nil
}
