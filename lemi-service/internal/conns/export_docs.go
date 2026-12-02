package conns

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
	"github.com/xuri/excelize/v2"
)

// 非关系库的导出（docs/drivers.md §8）：JSON（数组，嵌套对象原样、特殊类型写成 Extended JSON）、NDJSON（每行一篇）、
// CSV / TSV / Markdown / Excel（嵌套对象写成紧凑 JSON 文本）。来源是控制台查询（text）或整个集合（表格浏览接口分页读取）。

// docSource 依次给出一批批行；每批带自己的列（文档的字段并集可能每批不同）。
type docSource struct {
	next  func() (cols []driver.Column, rows [][]any, more bool, err error)
	close func()
}

func (s *Service) hExportDocs(srv *web.Server, w http.ResponseWriter, r *http.Request, c *Connection, lvl string, req *ExportRequest, ft [2]string) error {
	if req.Format == "sql" {
		return apperr.Bad("该数据库类型不能导出为 SQL INSERT，请选 JSON、NDJSON 或 CSV")
	}
	text := strings.TrimSpace(req.SQL)
	name := req.Filename
	if text == "" {
		if req.Table == "" {
			return apperr.Bad("请指定查询或集合")
		}
		if name == "" {
			name = req.Table
		}
	} else {
		info, _ := s.Info(c)
		cls := sqlclass.ClassifyLang(info.QueryLanguage, text)
		if !cls.ReturnsRows || cls.Kind != sqlclass.Read {
			return apperr.Bad("只能导出查询语句的结果")
		}
	}
	if name == "" {
		name = "result"
	}
	name += "-" + time.Now().Format("20060102-150405") + ft[1]
	u := web.UserOf(r)
	ip := web.ClientIP(r)
	reqCopy := *req
	tok := Downloads.Add(&downloads.Job{UserID: u.ID, Filename: name, ContentType: ft[0], Size: -1, Write: func(ctx context.Context, out io.Writer) error {
		n, err := s.exportDocs(ctx, u, c, lvl, text, &reqCopy, out)
		target := text
		if target == "" {
			target = strings.Trim(reqCopy.Database+"."+reqCopy.Table, ".")
		}
		srv.Audit.Record(audit.Entry{UserID: u.ID, Username: u.Username, WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, Source: audit.SrcUI, Action: "data.export",
			Target: reqCopy.Format, IP: ip, OK: err == nil, Error: errText(err)}, map[string]any{"sql": target, "rows": n, "where": reqCopy.Where})
		return err
	}})
	return web.OK(w, map[string]any{"url": "/api/v1/downloads/" + tok, "filename": name})
}

// docSourceFor 打开导出的数据来源。
func (s *Service) docSourceFor(ctx context.Context, u *accounts.User, c *Connection, lvl, text string, req *ExportRequest) (*docSource, error) {
	if text != "" {
		cs, err := s.OpenConsoleAt(ctx, u, c, lvl, Target{Catalog: req.Catalog, Database: req.Database}, audit.SrcUI, true, 0)
		if err != nil {
			return nil, err
		}
		cs.Q.SetCellLimit(64 << 20)
		var cols []driver.Column
		first := true
		return &docSource{close: func() { s.CloseConsole(cs.ID) }, next: func() ([]driver.Column, [][]any, bool, error) {
			if first {
				first = false
				res, err := cs.Q.Exec(ctx, text, nil, 2000)
				if err != nil {
					return nil, nil, false, err
				}
				if res.Kind != driver.KindRows {
					return nil, nil, false, apperr.Bad("这条语句没有返回结果集")
				}
				cols = res.Columns
				return cols, res.Rows, res.HasMore, nil
			}
			rows, more, err := cs.Q.Fetch(ctx, 5000)
			return cols, rows, more, err
		}}, nil
	}
	b, err := s.browser(ctx, c, req.Catalog)
	if err != nil {
		return nil, err
	}
	q := driver.DataRequest{Catalog: req.Catalog, Database: req.Database, Table: req.Table, Where: req.Where, OrderBy: req.OrderBy,
		Projection: req.Projection, Limit: 5000, CellLimit: 64 << 20}
	done := false
	return &docSource{close: func() {}, next: func() ([]driver.Column, [][]any, bool, error) {
		if done {
			return nil, nil, false, nil
		}
		page, err := b.BrowseData(ctx, q)
		if err != nil {
			return nil, nil, false, err
		}
		if page == nil || page.Result == nil {
			return nil, nil, false, nil
		}
		res := page.Result
		more := res.HasMore && len(res.Rows) > 0
		if res.Cursor != "" {
			q.Cursor = res.Cursor
		} else {
			q.Offset += len(res.Rows)
		}
		done = !more
		return res.Columns, res.Rows, more, nil
	}}, nil
}

// exportDocs 流式导出，返回行数。
func (s *Service) exportDocs(ctx context.Context, u *accounts.User, c *Connection, lvl, text string, req *ExportRequest, out io.Writer) (int64, error) {
	src, err := s.docSourceFor(ctx, u, c, lvl, text, req)
	if err != nil {
		return 0, err
	}
	defer src.close()
	header := req.Header == nil || *req.Header
	bw := bufio.NewWriterSize(out, 256<<10)
	defer bw.Flush()
	limit := int64(req.MaxRows)
	var n int64
	var names []string // 表格类格式的表头（第一批的列；后面新出现的字段不导出）
	var cw *csv.Writer
	var xl *excelize.File
	var sw *excelize.StreamWriter
	started := false
	start := func(cols []driver.Column) error {
		started = true
		for _, col := range cols {
			names = append(names, col.Name)
		}
		switch req.Format {
		case "csv", "tsv":
			if req.Format == "csv" {
				_, _ = bw.WriteString("\xEF\xBB\xBF")
			}
			cw = csv.NewWriter(bw)
			if req.Format == "tsv" {
				cw.Comma = '\t'
			}
			if header {
				return cw.Write(names)
			}
		case "json":
			_, _ = bw.WriteString("[\n")
		case "markdown":
			_, _ = bw.WriteString("| " + strings.Join(mdEscapeAll(names), " | ") + " |\n|" + strings.Repeat(" --- |", len(names)) + "\n")
		case "xlsx":
			xl = excelize.NewFile()
			var err error
			if sw, err = xl.NewStreamWriter("Sheet1"); err != nil {
				return err
			}
			if header {
				row := make([]any, len(names))
				for i, nm := range names {
					row[i] = nm
				}
				return sw.SetRow("A1", row)
			}
		}
		return nil
	}
	for {
		cols, rows, more, err := src.next()
		if err != nil {
			return n, err
		}
		if !started && len(cols) > 0 {
			if err := start(cols); err != nil {
				return n, err
			}
		}
		idx := map[string]int{}
		for i, col := range cols {
			idx[col.Name] = i
		}
		for _, row := range rows {
			if limit > 0 && n >= limit {
				more = false
				break
			}
			switch req.Format {
			case "json", "ndjson":
				b, err := docJSON(cols, row)
				if err != nil {
					return n, err
				}
				if req.Format == "ndjson" {
					_, _ = bw.Write(append(b, '\n'))
				} else {
					if n > 0 {
						_, _ = bw.WriteString(",\n")
					}
					_, _ = bw.Write(b)
				}
			default:
				rec := make([]string, len(names))
				for i, nm := range names {
					j, ok := idx[nm]
					if !ok || j >= len(row) {
						continue
					}
					rec[i], _ = cellText(row[j], req.NullText)
				}
				switch req.Format {
				case "csv", "tsv":
					if err := cw.Write(rec); err != nil {
						return n, err
					}
				case "markdown":
					for i := range rec {
						rec[i] = mdEscape(rec[i])
					}
					_, _ = bw.WriteString("| " + strings.Join(rec, " | ") + " |\n")
				case "xlsx":
					cells := make([]any, len(rec))
					for i, t := range rec {
						cells[i] = t
					}
					off := int64(1)
					if !header {
						off = 0
					}
					cell, _ := excelize.CoordinatesToCellName(1, int(n+off+1))
					if err := sw.SetRow(cell, cells); err != nil {
						return n, err
					}
				}
			}
			n++
		}
		if !more || ctx.Err() != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	switch req.Format {
	case "json":
		if !started {
			_, _ = bw.WriteString("[")
		}
		_, _ = bw.WriteString("\n]\n")
	case "csv", "tsv":
		if cw != nil {
			cw.Flush()
			if err := cw.Error(); err != nil {
				return n, err
			}
		}
	case "xlsx":
		if sw != nil {
			if err := sw.Flush(); err != nil {
				return n, err
			}
			if err := xl.Write(bw); err != nil {
				return n, err
			}
			_ = xl.Close()
		}
	}
	return n, bw.Flush()
}

// docJSON 把一行还原成一篇 JSON 文档：字段按列的顺序，$none 的字段省略，$json 展开，$ext 写成 Extended JSON。
func docJSON(cols []driver.Column, row []any) ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	first := true
	for i, col := range cols {
		if i >= len(row) {
			break
		}
		v, ok := driver.PlainJSON(row[i])
		if !ok {
			continue
		}
		k, _ := json.Marshal(col.Name)
		val, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.Write(k)
		b.WriteByte(':')
		b.Write(val)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}
