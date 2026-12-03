package redis

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// 还原校验（docs/drivers/redis.md §13.2）：在校验连接上找一个空逻辑库，按源库逐个还原进去，算内容哈希与清单比对，
// 比对完只删除还原进去的键（记在临时文件里），即使出错或取消也清理。

// Expect 是清单里一个源逻辑库的键数与哈希。
type Expect struct {
	Keys int64
	Hash string
}

// VerifyDB 是一个源逻辑库的比对结果。
type VerifyDB struct {
	Source       int
	ExpectedKeys int64
	GotKeys      int64
	ExpectedHash string
	GotHash      string
	Err          string
}

// VerifyReport 是校验报告。
type VerifyReport struct {
	TempDB      int
	Checked     []VerifyDB
	Cleaned     bool
	CleanErrors []string
	Restore     *RestoreResult
}

// pickEmptyDB 校验连接上的空逻辑库：从最大的库号往下找；集群要求整个集群为空。
func pickEmptyDB(ctx context.Context, ks Keyspace) (int, error) {
	counts, err := ks.KeyspaceCounts(ctx)
	if err != nil {
		return 0, err
	}
	n := ks.KeyspaceDatabases(ctx)
	for db := n - 1; db >= 0; db-- {
		if counts[db] == 0 {
			return db, nil
		}
	}
	if n == 1 {
		return 0, errors.New("校验连接是集群，需要整个集群为空才能做还原校验")
	}
	return 0, errors.New("校验连接上没有空的逻辑库，请换一个校验连接或清出一个逻辑库")
}

// keyLog 把还原进去的键记在临时文件里（清理时逐批删除）。
type keyLog struct {
	f *os.File
	w *bufio.Writer
	n int64
}

func newKeyLog(dir string) (*keyLog, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, "redis-verify-keys-*")
	if err != nil {
		return nil, err
	}
	return &keyLog{f: f, w: bufio.NewWriter(f)}, nil
}

func (l *keyLog) add(key []byte) error {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(key)))
	if _, err := l.w.Write(n[:]); err != nil {
		return err
	}
	_, err := l.w.Write(key)
	l.n++
	return err
}

// drain 删除记下的键并清空记录。
func (l *keyLog) drain(ctx context.Context, cl goredis.UniversalClient) error {
	if l.n == 0 {
		return nil
	}
	if err := l.w.Flush(); err != nil {
		return err
	}
	if _, err := l.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(l.f)
	var batch []string
	del := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, err := cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
			for _, k := range batch {
				p.Unlink(ctx, k)
			}
			return nil
		})
		batch = batch[:0]
		return err
	}
	var hdr [4]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		k := make([]byte, binary.BigEndian.Uint32(hdr[:]))
		if _, err := io.ReadFull(r, k); err != nil {
			return err
		}
		batch = append(batch, string(k))
		if len(batch) >= 500 {
			if err := del(); err != nil {
				return err
			}
		}
	}
	if err := del(); err != nil {
		return err
	}
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	if _, err := l.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	l.w.Reset(l.f)
	l.n = 0
	return nil
}

func (l *keyLog) close() {
	name := l.f.Name()
	l.f.Close()
	os.Remove(name)
}

// DigestDB 算一个逻辑库的键数与内容哈希（与备份时同一个算法）。
func DigestDB(ctx context.Context, ks Keyspace, db int) (int64, string, error) {
	var sum SumHash
	err := newKeyScanner().each(ctx, ks, db, func(batch []keyItem) error {
		for _, it := range batch {
			sum.Add(it.Key, KeyDigest(it.Dump, it.JSON, it.TTL > 0))
		}
		return nil
	})
	return sum.Count(), sum.Hex(), err
}

// Verify 把备份（commands 为真时是命令文本）还原到 ks 上的空逻辑库，逐个源库比对。tmpDir 放临时的键记录。
func Verify(ctx context.Context, ks Keyspace, r io.Reader, commands bool, expect map[int]Expect, tmpDir string) (*VerifyReport, error) {
	if !ks.KeyspaceWritable() {
		return nil, errors.New("校验连接是只读的")
	}
	tmp, err := pickEmptyDB(ctx, ks)
	if err != nil {
		return nil, err
	}
	rep := &VerifyReport{TempDB: tmp, Cleaned: true}
	cl, err := ks.KeyspaceClient(ctx, tmp)
	if err != nil {
		return nil, err
	}
	log, err := newKeyLog(tmpDir)
	if err != nil {
		return nil, err
	}
	defer log.close()
	// 结束时一定清理（即使 ctx 已取消）
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := log.drain(cctx, cl); err != nil {
			rep.Cleaned = false
			rep.CleanErrors = append(rep.CleanErrors, fmt.Sprintf("db%d：%v", tmp, err))
		}
	}()
	seen := map[int]bool{}
	opt := RestoreOptions{
		Mapping: map[int]int{},
		OnDB: func(src, dst int) error {
			if n, err := cl.DBSize(ctx).Result(); err != nil {
				return err
			} else if n != 0 {
				return fmt.Errorf("校验用的逻辑库 db%d 在校验过程中被写入了别的键", tmp)
			}
			return nil
		},
		OnKey: func(dst int, key []byte) error { return log.add(key) },
		OnDBEnd: func(src, dst int) error {
			seen[src] = true
			n, h, err := DigestDB(ctx, ks, tmp)
			d := VerifyDB{Source: src, ExpectedKeys: expect[src].Keys, ExpectedHash: expect[src].Hash, GotKeys: n, GotHash: h}
			if err != nil {
				d.Err = err.Error()
			}
			rep.Checked = append(rep.Checked, d)
			if err := log.drain(ctx, cl); err != nil {
				rep.Cleaned = false
				rep.CleanErrors = append(rep.CleanErrors, fmt.Sprintf("db%d：%v", tmp, err))
				return err
			}
			return nil
		},
	}
	// 每个源库都还原到同一个空逻辑库（一个库比对完清理了再还原下一个）
	for src := range expect {
		opt.Mapping[src] = tmp
	}
	rr, err := restoreTo(ctx, ks, r, opt, tmp, commands)
	rep.Restore = rr
	if err != nil {
		return rep, err
	}
	for src, e := range expect {
		if !seen[src] {
			rep.Checked = append(rep.Checked, VerifyDB{Source: src, ExpectedKeys: e.Keys, ExpectedHash: e.Hash, Err: "备份里没有这个逻辑库"})
		}
	}
	sort.Slice(rep.Checked, func(i, j int) bool { return rep.Checked[i].Source < rep.Checked[j].Source })
	return rep, nil
}

// restoreTo 还原，并保证备份里出现的任何逻辑库都映射到校验用的空库（不会写到别的库）。
func restoreTo(ctx context.Context, ks Keyspace, r io.Reader, opt RestoreOptions, tmp int, commands bool) (*RestoreResult, error) {
	guard := &forcedKeyspace{Keyspace: ks, db: tmp}
	if commands {
		return RestoreCommands(ctx, guard, r, opt)
	}
	return RestoreLemi(ctx, guard, r, opt)
}

// forcedKeyspace 无论请求哪个逻辑库都给校验用的空库。
type forcedKeyspace struct {
	Keyspace
	db int
}

func (f *forcedKeyspace) KeyspaceClient(ctx context.Context, db int) (goredis.UniversalClient, error) {
	return f.Keyspace.KeyspaceClient(ctx, f.db)
}
