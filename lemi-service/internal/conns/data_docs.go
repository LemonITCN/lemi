package conns

import (
	"context"
	"errors"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// 非关系库的表格浏览与编辑（docs/drivers.md §5）：条件、排序、键、变更都由驱动按自己的数据模型解释，
// 主干负责权限、只读、上限与审计。

func (q DataQuery) request() driver.DataRequest {
	return driver.DataRequest{Catalog: q.Catalog, Database: q.Database, Table: q.Table, Where: q.Where, OrderBy: q.OrderBy,
		Projection: q.Projection, Limit: q.Limit, Offset: q.Offset, Cursor: q.Cursor}
}

// browser 取驱动的表格浏览能力。浏览只读，驱动要求时用只读凭据的连接池。
func (s *Service) browser(ctx context.Context, c *Connection, catalog string) (driver.DataBrowser, error) {
	conn, _, err := s.OpenAt(ctx, c, catalog, true)
	if err != nil {
		return nil, err
	}
	b, ok := conn.(driver.DataBrowser)
	if !ok {
		return nil, apperr.Bad("该数据库类型不支持表格浏览")
	}
	return b, nil
}

// BrowseData 查询非关系库的一页数据。
func (s *Service) BrowseData(ctx context.Context, u *accounts.User, c *Connection, level string, q DataQuery) (*driver.DataPage, error) {
	b, err := s.browser(ctx, c, q.Catalog)
	if err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		q.Limit = 500
	}
	if max := s.set.System(ctx).MaxResultRows; max > 0 && q.Limit > max {
		q.Limit = max
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	start := time.Now()
	page, err := b.BrowseData(ctx, q.request())
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return nil, apperr.NotFound("对象")
		}
		return nil, apperr.Wrap("query_failed", err)
	}
	if page == nil || page.Result == nil {
		return nil, apperr.Wrap("query_failed", errors.New("驱动没有返回数据"))
	}
	r := page.Result
	if r.Kind == "" {
		r.Kind = driver.KindRows
	}
	if r.DurationMS == 0 {
		r.DurationMS = time.Since(start).Milliseconds()
	}
	if r.Editable == nil {
		r.Editable = &driver.Editable{OK: false, Reason: "该对象不能直接修改"}
	}
	if r.Editable.OK && !CanWrite(c, level) {
		r.Editable = &driver.Editable{OK: false, Reason: "你对这个连接只有读取权限"}
	}
	return page, nil
}

// ApplyData 提交非关系库的修改：预览（dry_run）只要读权限，执行要写权限且连接不是只读；每条命令记审计（来源 grid）。
func (s *Service) ApplyData(ctx context.Context, u *accounts.User, c *Connection, level string, req *ApplyRequest, ip string) (*driver.DataApplyResult, error) {
	if !req.DryRun && !CanWrite(c, level) {
		return nil, apperr.Forbidden("你对这个连接只有读取权限")
	}
	conn, key, err := s.OpenAt(ctx, c, req.Catalog, false)
	if err != nil {
		return nil, err
	}
	ed, ok := conn.(driver.DataEditor)
	if !ok {
		return nil, apperr.Bad("该数据库类型不支持表格编辑")
	}
	if len(req.Changes) == 0 {
		return nil, apperr.Bad("没有需要提交的修改")
	}
	changes := make([]driver.DataChange, len(req.Changes))
	for i, ch := range req.Changes {
		changes[i] = driver.DataChange{Op: ch.Op, Key: ch.Key, Set: ch.Set, Old: ch.Old, Values: ch.Values, Args: ch.Args, Raw: ch.raw}
	}
	start := time.Now()
	res, err := ed.ApplyData(ctx, driver.DataApply{Catalog: req.Catalog, Database: req.Database, Table: req.Table, Changes: changes, DryRun: req.DryRun})
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return nil, apperr.NotFound("对象")
		}
		return nil, apperr.Wrap("apply_failed", err)
	}
	if res.Statements == nil {
		res.Statements = []string{}
	}
	if req.DryRun {
		return res, nil
	}
	// 审计：已执行的每条命令，以及失败的那一条
	info, _ := s.Info(c)
	cs := &Console{UserID: u.ID, Username: u.Username, ConnID: c.ID, WorkspaceID: c.WorkspaceID, Language: info.QueryLanguage, Catalog: key.Catalog}
	sys := s.set.System(ctx)
	dur := time.Since(start).Milliseconds()
	for i, text := range res.Statements {
		var rec *driver.Result
		switch {
		case i == res.FailedAt:
			rec = &driver.Result{Kind: driver.KindError, Error: res.Error}
		case i < res.Applied:
			rec = &driver.Result{Kind: driver.KindExec, Affected: 1, DurationMS: dur}
		default:
			continue
		}
		cls := sqlclass.ClassifyLang(info.QueryLanguage, text)
		if cls.Kind == sqlclass.Other || cls.Kind == "" {
			cls.Kind = sqlclass.DML
		}
		s.record(ctx, cs, text, cls, rec, ExecOptions{Source: audit.SrcGrid, IP: ip}, sys.AuditSQLMaxLength)
	}
	return res, nil
}

// ReadCellData 取非关系库被截断的单元格的完整值（上限 16 MB）。
func (s *Service) ReadCellData(ctx context.Context, c *Connection, req driver.CellRequest) (any, driver.Column, error) {
	conn, _, err := s.OpenAt(ctx, c, req.Catalog, true)
	if err != nil {
		return nil, driver.Column{}, err
	}
	cr, ok := conn.(driver.CellReader)
	if !ok {
		return nil, driver.Column{}, apperr.Bad("该数据库类型不支持读取完整值")
	}
	req.Limit = 16 << 20
	v, col, err := cr.ReadCell(ctx, req)
	if errors.Is(err, driver.ErrNotFound) {
		return nil, col, apperr.NotFound("行")
	}
	if err != nil {
		return nil, col, apperr.Wrap("query_failed", err)
	}
	return v, col, nil
}
