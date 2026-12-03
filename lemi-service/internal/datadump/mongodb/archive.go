package mongodb

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc64"
	"io"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// mongodump 归档（mongodump --archive，解压后的字节流）的解析：
//
//	魔数 0x8199e26d（小端 4 字节）
//	头部 BSON {concurrent_collections, version, server_version, tool_version}
//	每个命名空间的元数据 BSON {db, collection, metadata（JSON 文本：options、indexes…）, size, type}
//	终止符 0xffffffff
//	数据：[命名空间头 BSON {db, collection, EOF:false}][文档…][终止符]，多个命名空间交错；
//	      一个命名空间结束时 [命名空间头 {EOF:true, CRC}][终止符]，CRC 是该命名空间全部文档字节的 CRC-64（ECMA）。

const archiveMagic uint32 = 0x8199e26d

// ArchiveNS 是归档里的一个命名空间。
type ArchiveNS struct {
	DB       string
	Coll     string
	Type     string // collection | view | timeseries
	Metadata string // mongodump 写的元数据（Extended JSON 文本）
	Docs     int64
	Hash     string // 内容哈希（HashAlgorithm），读完数据后才有
	CRCOK    bool   // 归档里的 CRC 与实际数据一致
	h        *Hasher
	crc      hash.Hash64
	eof      bool
}

// ArchiveSummary 是一个归档的概况。
type ArchiveSummary struct {
	FormatVersion string
	ServerVersion string
	ToolVersion   string
	Namespaces    []*ArchiveNS
}

// Find 按库名与集合名找命名空间。
func (s *ArchiveSummary) Find(db, coll string) *ArchiveNS {
	for _, n := range s.Namespaces {
		if n.DB == db && n.Coll == coll {
			return n
		}
	}
	return nil
}

type archiveReader struct {
	r *bufio.Reader
}

// next 读一篇 BSON 或终止符。读到流的结尾返回 io.EOF。
func (a *archiveReader) next() ([]byte, bool, error) {
	var lb [4]byte
	if _, err := io.ReadFull(a.r, lb[:]); err != nil {
		if err == io.ErrUnexpectedEOF {
			return nil, false, errors.New("归档在一篇文档中间结束，文件不完整")
		}
		return nil, false, err
	}
	n := binary.LittleEndian.Uint32(lb[:])
	if n == 0xffffffff {
		return nil, true, nil
	}
	if n < 5 || n > 64<<20 {
		return nil, false, fmt.Errorf("归档格式不正确（文档长度 %d）", n)
	}
	doc := make([]byte, n)
	copy(doc, lb[:])
	if _, err := io.ReadFull(a.r, doc[4:]); err != nil {
		return nil, false, errors.New("归档在一篇文档中间结束，文件不完整")
	}
	return doc, false, nil
}

// ArchiveHandler 是解析归档时的回调（可以为空）。
type ArchiveHandler struct {
	// Prelude 读完全部元数据后调用一次。
	Prelude func(s *ArchiveSummary) error
	// Doc 每篇文档。
	Doc func(ns *ArchiveNS, doc bson.Raw) error
	// EOF 一个命名空间的数据读完。
	EOF func(ns *ArchiveNS) error
}

// ScanArchive 解析归档：统计每个命名空间的文档数与内容哈希，并校验归档里的 CRC。
func ScanArchive(r io.Reader, h ArchiveHandler) (*ArchiveSummary, error) {
	ar := &archiveReader{r: bufio.NewReaderSize(r, 1<<20)}
	var mb [4]byte
	if _, err := io.ReadFull(ar.r, mb[:]); err != nil {
		return nil, errors.New("不是 mongodump 归档（太短）")
	}
	if binary.LittleEndian.Uint32(mb[:]) != archiveMagic {
		return nil, errors.New("不是 mongodump 归档（魔数不对）")
	}
	sum := &ArchiveSummary{}
	head, term, err := ar.next()
	if err != nil || term {
		return nil, errors.New("mongodump 归档的头部损坏")
	}
	hd := bson.Raw(head)
	sum.FormatVersion, _ = hd.Lookup("version").StringValueOK()
	sum.ServerVersion, _ = hd.Lookup("server_version").StringValueOK()
	sum.ToolVersion, _ = hd.Lookup("tool_version").StringValueOK()
	byName := map[string]*ArchiveNS{}
	key := func(db, coll string) string { return db + "\x00" + coll }
	for {
		doc, term, err := ar.next()
		if err != nil {
			return nil, fmt.Errorf("mongodump 归档的元数据损坏：%w", err)
		}
		if term {
			break
		}
		d := bson.Raw(doc)
		ns := &ArchiveNS{h: NewHasher(), crc: crc64.New(crc64.MakeTable(crc64.ECMA))}
		ns.DB, _ = d.Lookup("db").StringValueOK()
		ns.Coll, _ = d.Lookup("collection").StringValueOK()
		ns.Type, _ = d.Lookup("type").StringValueOK()
		ns.Metadata, _ = d.Lookup("metadata").StringValueOK()
		if ns.Type == "" {
			ns.Type = "collection"
		}
		sum.Namespaces = append(sum.Namespaces, ns)
		byName[key(ns.DB, ns.Coll)] = ns
		if ns.Type == "timeseries" {
			byName[key(ns.DB, "system.buckets."+ns.Coll)] = ns
		}
	}
	if h.Prelude != nil {
		if err := h.Prelude(sum); err != nil {
			return nil, err
		}
	}
	var cur *ArchiveNS
	expectHeader := true
	for {
		doc, term, err := ar.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if term {
			expectHeader, cur = true, nil
			continue
		}
		if expectHeader {
			d := bson.Raw(doc)
			db, _ := d.Lookup("db").StringValueOK()
			coll, _ := d.Lookup("collection").StringValueOK()
			ns := byName[key(db, coll)]
			if ns == nil {
				// 元数据里没有的命名空间（例如 oplog）：照样统计
				ns = &ArchiveNS{DB: db, Coll: coll, Type: "collection", h: NewHasher(), crc: crc64.New(crc64.MakeTable(crc64.ECMA))}
				sum.Namespaces = append(sum.Namespaces, ns)
				byName[key(db, coll)] = ns
			}
			if eof, _ := d.Lookup("EOF").BooleanOK(); eof {
				ns.eof = true
				want, _ := d.Lookup("CRC").AsInt64OK()
				ns.CRCOK = uint64(want) == ns.crc.Sum64()
				ns.Docs, ns.Hash = ns.h.Count(), ns.h.Sum()
				if !ns.CRCOK && want != 0 {
					return nil, fmt.Errorf("归档里 %s.%s 的数据校验和不对，文件可能已损坏", db, coll)
				}
				if h.EOF != nil {
					if err := h.EOF(ns); err != nil {
						return nil, err
					}
				}
			}
			cur, expectHeader = ns, false
			continue
		}
		if cur == nil {
			return nil, errors.New("mongodump 归档格式不正确（文档不属于任何命名空间）")
		}
		cur.h.Add(doc)
		_, _ = cur.crc.Write(doc)
		if h.Doc != nil {
			if err := h.Doc(cur, doc); err != nil {
				return nil, err
			}
		}
	}
	for _, ns := range sum.Namespaces {
		if !ns.eof {
			ns.Docs, ns.Hash = ns.h.Count(), ns.h.Sum()
		}
	}
	return sum, nil
}

// archiveMeta 解析 mongodump 的元数据文本，取集合选项与索引。
func archiveMeta(text string) (bson.Raw, []bson.Raw, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil, nil
	}
	var meta bson.Raw
	if err := bson.UnmarshalExtJSON([]byte(text), false, &meta); err != nil {
		return nil, nil, err
	}
	var opts bson.Raw
	if v, err := meta.LookupErr("options"); err == nil {
		opts, _ = v.DocumentOK()
	}
	var indexes []bson.Raw
	if v, err := meta.LookupErr("indexes"); err == nil {
		vals, _ := bson.Raw(v.Value).Values()
		for _, x := range vals {
			if d, ok := x.DocumentOK(); ok {
				indexes = append(indexes, d)
			}
		}
	}
	return opts, indexes, nil
}

// RestoreArchive 用 Lemi 自己的实现还原 mongodump 归档（本平台没有 mongorestore 时用）：按元数据建集合、插入文档、
// 数据读完后建索引，视图最后创建。时序集合的数据在归档里是内部的桶格式，这里跳过并给出警告（请用 mongorestore）。
func RestoreArchive(ctx context.Context, client *mongo.Client, r io.Reader, opt ImportOptions) (*ImportResult, error) {
	res := &ImportResult{Databases: []string{}}
	type target struct {
		db      *mongo.Database
		name    string
		in      *inserter
		indexes []bson.Raw
	}
	targets := map[*ArchiveNS]*target{}
	var views []*ArchiveNS
	seenDB := map[string]bool{}
	h := ArchiveHandler{
		Prelude: func(s *ArchiveSummary) error {
			for _, ns := range s.Namespaces {
				if !opt.wanted(ns.DB) || strings.HasPrefix(ns.Coll, "system.") {
					continue
				}
				opts, indexes, err := archiveMeta(ns.Metadata)
				if err != nil {
					return fmt.Errorf("%s.%s 的元数据损坏：%w", ns.DB, ns.Coll, err)
				}
				tdb := opt.target(ns.DB)
				db := client.Database(tdb)
				if !seenDB[tdb] {
					seenDB[tdb] = true
					res.Databases = append(res.Databases, tdb)
				}
				if opt.Drop {
					if err := dropIfExists(ctx, db, ns.Coll); err != nil {
						return fmt.Errorf("删除 %s.%s 失败：%w", tdb, ns.Coll, err)
					}
				}
				switch ns.Type {
				case "view":
					views = append(views, ns)
					continue
				case "timeseries":
					res.Warnings = append(res.Warnings, fmt.Sprintf("时序集合 %s.%s 没有还原（归档里是内部的桶格式，请用 mongorestore 还原）", ns.DB, ns.Coll))
					continue
				}
				if err := createColl(ctx, db, ns.Coll, opts); err != nil {
					return fmt.Errorf("创建 %s.%s 失败：%w", tdb, ns.Coll, err)
				}
				res.Collections++
				t := &target{db: db, name: ns.Coll, in: newInserter(ctx, db.Collection(ns.Coll), &opt), indexes: indexes}
				if opts != nil {
					if _, err := opts.LookupErr("validator"); err == nil {
						t.in.bypass = true
					}
				}
				targets[ns] = t
				if opt.Progress != nil {
					opt.Progress(tdb, ns.Coll)
				}
			}
			return nil
		},
		Doc: func(ns *ArchiveNS, doc bson.Raw) error {
			t := targets[ns]
			if t == nil {
				return nil
			}
			return t.in.put(doc)
		},
		EOF: func(ns *ArchiveNS) error {
			t := targets[ns]
			if t == nil {
				return nil
			}
			if err := t.in.flush(); err != nil {
				return fmt.Errorf("还原 %s.%s 失败：%w", ns.DB, ns.Coll, err)
			}
			res.Documents += t.in.n
			n, err := createIndexes(ctx, t.db, t.name, t.indexes)
			if err != nil {
				return fmt.Errorf("给 %s.%s 建索引失败：%w", ns.DB, ns.Coll, err)
			}
			res.Indexes += n
			delete(targets, ns)
			return nil
		},
	}
	if _, err := ScanArchive(r, h); err != nil {
		return nil, err
	}
	// 没有 EOF 标记的命名空间（理论上不会出现）
	for ns, t := range targets {
		if err := t.in.flush(); err != nil {
			return nil, fmt.Errorf("还原 %s.%s 失败：%w", ns.DB, ns.Coll, err)
		}
		res.Documents += t.in.n
		n, err := createIndexes(ctx, t.db, t.name, t.indexes)
		if err != nil {
			return nil, err
		}
		res.Indexes += n
	}
	for _, ns := range views {
		opts, _, err := archiveMeta(ns.Metadata)
		if err != nil {
			return nil, err
		}
		if err := createColl(ctx, client.Database(opt.target(ns.DB)), ns.Coll, opts); err != nil {
			return nil, fmt.Errorf("创建视图 %s.%s 失败：%w", ns.DB, ns.Coll, err)
		}
		res.Views++
	}
	return res, nil
}
