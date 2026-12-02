package conns

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
)

// 非关系库的导入（docs/drivers.md §8）：JSON（文档数组）、NDJSON（每行一篇）原样写入；CSV / TSV / XLSX 按字段映射写入，值为文本。
// 每 500 篇一批交给驱动的 DataEditor（insert）。文档库一般不能整体回滚：失败时报告已导入的数量。

// docReader 流式读文档。
type docReader struct {
	f     *os.File
	dec   *json.Decoder
	array bool
	line  int64
}

func openDocs(p *pendingImport) (*docReader, error) {
	f, err := os.Open(p.path)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(f, 1<<20)
	if b, _ := br.Peek(3); len(b) == 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		_, _ = br.Discard(3)
	}
	dec := json.NewDecoder(br)
	dec.UseNumber()
	r := &docReader{f: f, dec: dec}
	if p.format == "json" {
		t, err := dec.Token()
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("不是合法的 JSON：%w", err)
		}
		if d, ok := t.(json.Delim); !ok || d != '[' {
			f.Close()
			return nil, errors.New("JSON 文件必须是文档数组（[{...}, {...}]）；每行一篇请用 .ndjson")
		}
		r.array = true
	}
	return r, nil
}

// Next 下一篇文档；读完返回 io.EOF。
func (r *docReader) Next() (map[string]any, error) {
	if r.array && !r.dec.More() {
		return nil, io.EOF
	}
	var raw json.RawMessage
	if err := r.dec.Decode(&raw); err != nil {
		if err == io.EOF {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("第 %d 篇文档不是合法的 JSON：%w", r.line+1, err)
	}
	r.line++
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, fmt.Errorf("第 %d 篇不是 JSON 对象", r.line)
	}
	return doc, nil
}

func (r *docReader) Close() error { return r.f.Close() }

// previewDocs 读前 n 篇文档与字段并集。
func previewDocs(p *pendingImport, n int) ([]map[string]any, []string, error) {
	r, err := openDocs(p)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	var docs []map[string]any
	var fields []string
	seen := map[string]bool{}
	for len(docs) < n {
		d, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		docs = append(docs, d)
		for _, k := range orderedKeys(d) {
			if !seen[k] {
				seen[k] = true
				fields = append(fields, k)
			}
		}
	}
	if docs == nil {
		docs = []map[string]any{}
	}
	if fields == nil {
		fields = []string{}
	}
	return docs, fields, nil
}

// orderedKeys 文档的键（_id 在最前，其余按字母序；JSON 解码后原顺序已丢失）。
func orderedKeys(d map[string]any) []string {
	keys := make([]string, 0, len(d))
	for k := range d {
		if k != "_id" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if _, ok := d["_id"]; ok {
		keys = append([]string{"_id"}, keys...)
	}
	return keys
}

// wireDoc 把 JSON 文档转成变更集里的值：字符串原样，其余（数字、布尔、对象、数组）包成 {"$json": …}，
// 驱动据此还原类型（Mongo 按 Extended JSON relaxed 解释 $oid、$date 等）。
func wireDoc(d map[string]any) map[string]any {
	out := make(map[string]any, len(d))
	for k, v := range d {
		switch x := v.(type) {
		case nil, string:
			out[k] = x
		default:
			out[k] = map[string]any{"$json": x}
		}
	}
	return out
}

func (s *Service) importDocs(srv *web.Server, w http.ResponseWriter, r *http.Request, c *Connection, p *pendingImport, req *ImportRequest) error {
	conn, _, err := s.OpenAt(r.Context(), c, req.Catalog, false)
	if err != nil {
		return err
	}
	ed, ok := conn.(driver.DataEditor)
	if !ok {
		return apperr.Bad("该数据库类型不支持导入")
	}
	if req.Table == "" {
		return apperr.Bad("请选择要导入到的集合")
	}
	// 数据来源：JSON / NDJSON 直接读文档；表格文件按映射组装
	var next func() (map[string]any, error)
	var closer func() error
	switch p.format {
	case "json", "ndjson":
		dr, err := openDocs(p)
		if err != nil {
			return apperr.Bad("%s", err.Error())
		}
		next, closer = func() (map[string]any, error) {
			d, err := dr.Next()
			if err != nil {
				return nil, err
			}
			return wireDoc(d), nil
		}, dr.Close
	default:
		if len(req.Mapping) == 0 {
			return apperr.Bad("请至少映射一个字段")
		}
		rr, _, err := openRows(p, req.Sheet)
		if err != nil {
			return apperr.Bad("%s", err.Error())
		}
		lineNo := 0
		next, closer = func() (map[string]any, error) {
			for {
				row, err := rr.Next()
				if err != nil {
					return nil, err
				}
				lineNo++
				if lineNo == 1 && req.Header {
					continue
				}
				doc := map[string]any{}
				for field, i := range req.Mapping {
					if i < 0 || i >= len(row) {
						continue
					}
					sv := row[i]
					switch {
					case req.NullText != "" && sv == req.NullText:
						doc[field] = nil
					case req.EmptyAsNull && sv == "":
						doc[field] = nil
					default:
						doc[field] = sv
					}
				}
				return doc, nil
			}
		}, rr.Close
	}
	defer closer()
	ctx := r.Context()
	start := time.Now()
	var inserted, failed int64
	var errs []string
	var batch []driver.DataChange
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		res, err := ed.ApplyData(ctx, driver.DataApply{Catalog: req.Catalog, Database: req.Database, Table: req.Table, Changes: batch})
		if err == nil && res.FailedAt >= 0 {
			err = errors.New(res.Error)
		}
		if err != nil && req.SkipErrors {
			done := 0
			if res != nil {
				done = res.Applied
			}
			inserted += int64(done)
			// 失败那批里没执行到的逐篇重试，跳过出错的
			for _, ch := range batch[done:] {
				r1, e := ed.ApplyData(ctx, driver.DataApply{Catalog: req.Catalog, Database: req.Database, Table: req.Table, Changes: []driver.DataChange{ch}})
				if e == nil && r1.FailedAt >= 0 {
					e = errors.New(r1.Error)
				}
				if e != nil {
					failed++
					if len(errs) < 50 {
						errs = append(errs, e.Error())
					}
				} else {
					inserted++
				}
			}
			batch = batch[:0]
			return nil
		}
		if err != nil {
			if res != nil {
				inserted += int64(res.Applied)
			}
			return err
		}
		inserted += int64(res.Applied)
		batch = batch[:0]
		return nil
	}
	var runErr error
	for {
		doc, err := next()
		if err == io.EOF {
			break
		}
		if err != nil {
			runErr = err
			break
		}
		batch = append(batch, driver.DataChange{Op: "insert", Values: doc})
		if len(batch) >= 500 {
			if err := flush(); err != nil {
				runErr = err
				break
			}
		}
		if ctx.Err() != nil {
			runErr = ctx.Err()
			break
		}
	}
	if runErr == nil {
		runErr = flush()
	}
	srv.AuditR(r, audit.Entry{Action: "data.import", WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, Target: req.Database + "." + req.Table, OK: runErr == nil, Error: errText(runErr),
		DurationMS: time.Since(start).Milliseconds()}, map[string]any{"inserted": inserted, "failed": failed, "format": p.format})
	if runErr != nil {
		return apperr.Bad("导入中断：已导入 %d 篇，之后出错：%v（文档库不能整体撤销，已导入的部分保留）", inserted, runErr)
	}
	importsMu.Lock()
	delete(imports, req.ImportID)
	importsMu.Unlock()
	_ = os.Remove(p.path)
	if errs == nil {
		errs = []string{}
	}
	return web.OK(w, map[string]any{"inserted": inserted, "failed": failed, "errors": errs, "duration_ms": time.Since(start).Milliseconds()})
}
