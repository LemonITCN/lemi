package conns

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
	"github.com/go-chi/chi/v5"
)

// 通用接口（docs/drivers.md §3、§7）：对象树 /nav、对象管理动作 /actions、通用监控与账号。

// hNav GET /connections/{cid}/nav?path=<JSON 数组>&catalog=&cursor=&filter=&limit=
func (s *Service) hNav(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	c, _, err := s.conn(r, LevelRead)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	var path []string
	if p := strings.TrimSpace(q.Get("path")); p != "" {
		if err := json.Unmarshal([]byte(p), &path); err != nil {
			return apperr.Bad("path 必须是 JSON 字符串数组")
		}
	}
	if len(path) > 16 {
		return apperr.Bad("path 层级过深")
	}
	limit := web.QueryInt(r, "limit", 0)
	if limit < 0 || limit > 5000 {
		limit = 0
	}
	catalog := catalogOf(r)
	res, err := s.Navigate(r.Context(), c, driver.NavRequest{Path: path, Catalog: catalog, Cursor: q.Get("cursor"), Filter: q.Get("filter"), Limit: limit})
	if err != nil {
		return err
	}
	return web.OK(w, res)
}

// Navigate 取对象树的一层。驱动实现 driver.Navigator；只实现了 SQLConn 的关系库用通用适配器。
func (s *Service) Navigate(ctx context.Context, c *Connection, req driver.NavRequest) (*driver.NavResult, error) {
	conn, _, err := s.OpenAt(ctx, c, req.Catalog, false)
	if err != nil {
		return nil, err
	}
	var res *driver.NavResult
	switch n := conn.(type) {
	case driver.Navigator:
		res, err = n.Navigate(ctx, req)
	case driver.SQLConn:
		info, _ := s.Info(c)
		res, err = driver.NavigateSQL(ctx, n, info, req, driver.SQLNavOptions{Catalog: req.Catalog})
	default:
		return nil, apperr.Bad("该数据库类型不支持对象树")
	}
	if errors.Is(err, driver.ErrNotFound) {
		return nil, apperr.NotFound("对象")
	}
	if err != nil {
		return nil, apperr.Wrap("meta_failed", err)
	}
	if res.Nodes == nil {
		res.Nodes = []driver.NavNode{}
	}
	for i := range res.Nodes {
		fixNode(&res.Nodes[i])
	}
	return res, nil
}

// fixNode 补齐节点的必填字段（JSON 里不出现 null）。
func fixNode(n *driver.NavNode) {
	if n.Actions == nil {
		n.Actions = []string{}
	}
	if n.Path == nil {
		n.Path = []string{}
	}
	if n.Key == "" {
		n.Key = driver.NavKey(n.Path...)
	}
	for i := range n.Children {
		fixNode(&n.Children[i])
	}
}

// hAction POST /connections/{cid}/actions {action, catalog, db, table, params, execute}：对象树上的管理动作，先预览后执行。
func (s *Service) hAction(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	var req struct {
		driver.ActionRequest
		Execute bool `json:"execute"`
	}
	if err := web.ReadJSON(r, &req); err != nil {
		return err
	}
	req.Action = strings.TrimSpace(req.Action)
	if req.Action == "" {
		return apperr.Bad("请指定动作")
	}
	min := LevelRead
	if req.Execute {
		min = LevelWrite
	}
	c, _, err := s.conn(r, min)
	if err != nil {
		return err
	}
	conn, _, err := s.OpenAt(r.Context(), c, req.Catalog, false)
	if err != nil {
		return err
	}
	oa, ok := conn.(driver.ObjectAdmin)
	if !ok {
		return apperr.Bad("该数据库类型不支持这个操作")
	}
	plan, err := oa.PlanAction(r.Context(), req.ActionRequest)
	if errors.Is(err, driver.ErrUnsupported) {
		return apperr.Bad("该数据库类型不支持这个操作")
	}
	if errors.Is(err, driver.ErrNotFound) {
		return apperr.NotFound("对象")
	}
	if err != nil {
		return apperr.Wrap("action_invalid", err)
	}
	target := strings.Trim(req.Database+"."+req.Table, ".")
	return s.runPlan(srv, w, r, c, req.Catalog, "object."+req.Action, target, plan, req.Execute)
}

// runPlan 预览（返回步骤文本）或执行一个计划：执行时逐步运行、逐步记审计，遇错即停并报告执行到第几步。
// 调用方已按 execute 检查过写权限（Require LevelWrite 会拒绝只读连接）。
func (s *Service) runPlan(srv *web.Server, w http.ResponseWriter, r *http.Request, c *Connection, catalog, action, target string, plan *driver.Plan, execute bool) error {
	if plan == nil {
		plan = &driver.Plan{}
	}
	out := map[string]any{"statements": plan.Texts(), "atomic": plan.Atomic, "warnings": plan.Warnings}
	if plan.Count != nil {
		out["count"] = *plan.Count
	}
	if plan.Warnings == nil {
		out["warnings"] = []string{}
	}
	if !execute {
		return web.OK(w, out)
	}
	applied, failedAt, errMsg := 0, -1, ""
	for i, st := range plan.Steps {
		start := time.Now()
		var err error
		if st.Run != nil {
			err = st.Run(r.Context())
		}
		detail := map[string]any{"sql": st.Text, "step": i + 1}
		if catalog != "" {
			detail["catalog"] = catalog
		}
		srv.AuditR(r, audit.Entry{Action: action, WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, Target: target, OK: err == nil, Error: errText(err),
			DurationMS: time.Since(start).Milliseconds()}, detail)
		if err != nil {
			failedAt, errMsg = i, err.Error()
			break
		}
		applied++
	}
	out["applied"], out["failed_at"] = applied, failedAt
	if errMsg != "" {
		out["error"] = errMsg
	}
	if len(plan.Result) > 0 {
		out["result"] = plan.Result
	}
	return web.OK(w, out)
}

// ---------------- 通用监控 ----------------

// hMonitorSections GET /connections/{cid}/monitor：监控分区的元数据。MySQL / SQLite（driver.Monitor）返回 generic=false，
// 界面用自己的专门页面；新驱动（driver.MonitorProvider）返回分区定义，界面通用渲染。
func (s *Service) hMonitorSections(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	c, lvl, err := s.conn(r, LevelRead)
	if err != nil {
		return err
	}
	conn, err := s.Open(r.Context(), c)
	if err != nil {
		return err
	}
	if _, ok := conn.(driver.Monitor); ok {
		return web.OK(w, map[string]any{"generic": false, "sections": []driver.MonitorSection{}})
	}
	mp, ok := conn.(driver.MonitorProvider)
	if !ok {
		return apperr.Bad("该数据库类型不支持监控")
	}
	secs, err := mp.MonitorSections(r.Context())
	if err != nil {
		return apperr.Wrap("monitor_failed", err)
	}
	out := []driver.MonitorSection{}
	manage := LevelAtLeast(lvl, LevelManage)
	for _, sec := range secs {
		if sec.Manage && !manage {
			continue
		}
		if !manage {
			sec.Actions = nil
		}
		out = append(out, sec)
	}
	return web.OK(w, map[string]any{"generic": true, "sections": out})
}

func (s *Service) section(ctx context.Context, mp driver.MonitorProvider, id string) (*driver.MonitorSection, error) {
	secs, err := mp.MonitorSections(ctx)
	if err != nil {
		return nil, apperr.Wrap("monitor_failed", err)
	}
	for i := range secs {
		if secs[i].ID == id {
			return &secs[i], nil
		}
	}
	return nil, apperr.NotFound("监控项")
}

func (s *Service) monitorGeneric(w http.ResponseWriter, r *http.Request, mp driver.MonitorProvider, lvl string) error {
	what := chi.URLParam(r, "what")
	sec, err := s.section(r.Context(), mp, what)
	if err != nil {
		return err
	}
	if sec.Manage && !LevelAtLeast(lvl, LevelManage) {
		return apperr.Forbidden("你对这个连接没有足够的权限")
	}
	q := map[string]string{}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			q[k] = v[0]
		}
	}
	d, err := mp.MonitorData(r.Context(), what, q)
	if errors.Is(err, driver.ErrUnsupported) {
		return apperr.Bad("%s", err.Error())
	}
	if err != nil {
		return apperr.Wrap("monitor_failed", err)
	}
	if d == nil {
		d = &driver.MonitorData{}
	}
	return web.OK(w, map[string]any{"data": d, "at": time.Now().UnixMilli(), "generic": true})
}

// hMonitorAction POST /connections/{cid}/monitor/action {section, action, id}：对监控表格的一行执行动作（取消、断开），只限连接管理者。
func (s *Service) hMonitorAction(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	c, _, err := s.conn(r, LevelManage)
	if err != nil {
		return err
	}
	var req struct {
		Section string `json:"section"`
		Action  string `json:"action"`
		ID      string `json:"id"`
	}
	if err := web.ReadJSON(r, &req); err != nil {
		return err
	}
	conn, err := s.Open(r.Context(), c)
	if err != nil {
		return err
	}
	mp, ok := conn.(driver.MonitorProvider)
	if !ok {
		return apperr.Bad("该数据库类型不支持")
	}
	sec, err := s.section(r.Context(), mp, req.Section)
	if err != nil {
		return err
	}
	known := false
	for _, a := range sec.Actions {
		known = known || a.ID == req.Action
	}
	if !known {
		return apperr.Bad("不支持的操作")
	}
	err = mp.MonitorAction(r.Context(), req.Section, req.Action, req.ID)
	srv.AuditR(r, audit.Entry{Action: "monitor." + req.Action, WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, Target: req.ID, OK: err == nil, Error: errText(err)},
		map[string]any{"section": req.Section})
	if errors.Is(err, driver.ErrUnsupported) {
		return apperr.Bad("该数据库类型不支持这个操作")
	}
	if err != nil {
		return apperr.Wrap("monitor_failed", err)
	}
	return web.OK(w, map[string]any{"ok": true})
}

// ---------------- 通用账号 ----------------

func (s *Service) accountAdmin(r *http.Request, min string) (*Connection, driver.AccountAdmin, error) {
	c, _, err := s.conn(r, min)
	if err != nil {
		return nil, nil, err
	}
	conn, err := s.Open(r.Context(), c)
	if err != nil {
		return nil, nil, err
	}
	aa, ok := conn.(driver.AccountAdmin)
	if !ok {
		return nil, nil, apperr.Bad("该数据库类型不支持通用账号管理")
	}
	return c, aa, nil
}

// hAccounts GET /connections/{cid}/accounts：账号页元数据与账号列表（连接管理者）。
func (s *Service) hAccounts(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	_, aa, err := s.accountAdmin(r, LevelManage)
	if err != nil {
		return err
	}
	info, err := aa.AccountsInfo(r.Context())
	if err != nil {
		return apperr.Wrap("users_failed", err)
	}
	list, err := aa.ListAccounts(r.Context())
	if err != nil {
		return apperr.Wrap("users_failed", err)
	}
	if list == nil {
		list = []map[string]any{}
	}
	return web.OK(w, map[string]any{"info": info, "accounts": list})
}

// hAccountDetail GET /connections/{cid}/accounts/detail?key=<JSON 对象>：一个账号的授权或规则。
func (s *Service) hAccountDetail(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	_, aa, err := s.accountAdmin(r, LevelManage)
	if err != nil {
		return err
	}
	key := map[string]string{}
	if err := json.Unmarshal([]byte(r.URL.Query().Get("key")), &key); err != nil {
		return apperr.Bad("key 必须是 JSON 对象")
	}
	d, err := aa.AccountDetail(r.Context(), key)
	if errors.Is(err, driver.ErrNotFound) {
		return apperr.NotFound("账号")
	}
	if err != nil {
		return apperr.Wrap("users_failed", err)
	}
	return web.OK(w, d)
}

// hAccountPlan POST /connections/{cid}/accounts/plan {op, params, execute}：生成账号操作（口令打码的预览），execute=true 时执行。
func (s *Service) hAccountPlan(srv *web.Server, w http.ResponseWriter, r *http.Request) error {
	c, aa, err := s.accountAdmin(r, LevelManage)
	if err != nil {
		return err
	}
	var req struct {
		Op      string         `json:"op"`
		Params  map[string]any `json:"params"`
		Execute bool           `json:"execute"`
	}
	if err := web.ReadJSON(r, &req); err != nil {
		return err
	}
	if req.Execute && c.ReadOnly {
		return apperr.Forbidden("该连接设为只读")
	}
	plan, err := aa.PlanAccount(r.Context(), req.Op, req.Params)
	if errors.Is(err, driver.ErrUnsupported) {
		return apperr.Bad("不支持的账号操作")
	}
	if err != nil {
		return apperr.Wrap("users_invalid", err)
	}
	return s.runPlan(srv, w, r, c, "", "dbuser."+req.Op, "", plan, req.Execute)
}
