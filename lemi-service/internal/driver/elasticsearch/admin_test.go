package elasticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 结构、设计器、对象动作、监控与账号（真实服务器）。

// planRunner 让「返回计划与错误」的调用可以直接传进来执行。
func planRunner(t *testing.T) func(plan *driver.Plan, err error) *driver.Plan {
	return func(plan *driver.Plan, err error) *driver.Plan {
		t.Helper()
		return runPlan(t, plan, err)
	}
}

func runPlan(t *testing.T, plan *driver.Plan, err error) *driver.Plan {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	for i, st := range plan.Steps {
		if err := st.Run(context.Background()); err != nil {
			t.Fatalf("第 %d 步 %s：%v", i+1, st.Text, err)
		}
	}
	return plan
}

func design(t *testing.T, c *Conn, table string, spec any) (*driver.Plan, error) {
	t.Helper()
	raw, _ := json.Marshal(spec)
	return c.PlanDesign(context.Background(), driver.DesignRequest{Database: DB, Table: table, Spec: raw})
}

func action(c *Conn, act, table string, params map[string]any) (*driver.Plan, error) {
	return c.PlanAction(context.Background(), driver.ActionRequest{Action: act, Database: DB, Table: table, Params: params})
}

func TestESStructureAndAdmin(t *testing.T) {
	for _, tg := range esTargets(t) {
		t.Run(tg.name, func(t *testing.T) {
			c := openES(t, tg.params, false)
			run := planRunner(t)
			p := randName("lemi-a")
			cleanup(t, c, p)
			ctx := context.Background()
			idx := p + "-idx"
			// 设计器：新建索引（预览不执行，执行后存在）
			plan, err := design(t, c, "", map[string]any{"kind": "index", "name": idx,
				"settings": map[string]any{"index.number_of_shards": 1, "index.number_of_replicas": 0},
				"mappings": map[string]any{"properties": map[string]any{"title": map[string]any{"type": "text"}}},
				"aliases":  map[string]any{idx + "-r": map[string]any{}}})
			if err != nil || len(plan.Steps) != 1 || !strings.HasPrefix(plan.Steps[0].Text, "PUT "+idx+"\n") {
				t.Fatalf("新建索引的预览不对：%+v %v", plan, err)
			}
			if _, err := c.Collection(ctx, "", DB, idx); !errors.Is(err, driver.ErrNotFound) {
				t.Fatalf("预览不应建出索引：%v", err)
			}
			runPlan(t, plan, nil)
			if _, err := design(t, c, "", map[string]any{"name": "Bad_Name"}); err == nil {
				t.Fatal("大写的索引名应被拒绝")
			}
			// 追加字段、改动态设置、改静态设置报错、别名全集
			run(design(t, c, idx, map[string]any{"add_fields": map[string]any{"properties": map[string]any{"isbn": map[string]any{"type": "keyword"}}},
				"settings": map[string]any{"index.number_of_replicas": "0", "index.refresh_interval": "5s"}}))
			plan, err = design(t, c, idx, map[string]any{"settings": map[string]any{"index.refresh_interval": "5s"}})
			if err != nil || len(plan.Steps) != 0 {
				t.Fatalf("没有变化时计划应为空：%+v %v", plan, err)
			}
			if _, err := design(t, c, idx, map[string]any{"settings": map[string]any{"number_of_shards": 3}}); err == nil || !strings.Contains(err.Error(), "静态设置") {
				t.Fatalf("静态设置应报错：%v", err)
			}
			run(design(t, c, idx, map[string]any{"aliases": map[string]any{idx + "-w": map[string]any{"is_write_index": true}}}))
			ci, err := c.Collection(ctx, "", DB, idx)
			if err != nil || ci.Kind != "index" || strings.Join(ci.Aliases, ",") != idx+"-w" {
				t.Fatalf("索引结构不对：%+v %v", ci, err)
			}
			var names []string
			for _, f := range ci.Fields {
				names = append(names, f.Name)
			}
			if strings.Join(names, ",") != "isbn,title" || ci.Extra["primaries"] != "1" || ci.Extra["status"] != "open" {
				t.Fatalf("字段或附加信息不对：%v %+v", names, ci.Extra)
			}
			if ds, ok := ci.Extra["dynamic_settings"].([]string); !ok || len(ds) == 0 {
				t.Fatal("应给出可修改的设置清单")
			}
			// 别名的结构；对象动作：加别名、去别名、关闭打开、刷新、强制合并
			ai, err := c.Collection(ctx, "", DB, idx+"-w")
			if err != nil || ai.Kind != "alias" || len(ai.Extra["indices"].([]map[string]any)) != 1 {
				t.Fatalf("别名结构不对：%+v %v", ai, err)
			}
			run(action(c, "es_add_alias", idx, map[string]any{"name": idx + "-f", "body": `{"filter": {"term": {"isbn": "x"}}}`}))
			run(action(c, "es_remove_alias", idx, map[string]any{"name": idx + "-f"}))
			for _, a := range []string{"es_close", "es_open", "es_refresh", "es_flush", "es_clear_cache"} {
				run(action(c, a, idx, nil))
			}
			run(action(c, "es_forcemerge", idx, map[string]any{"max_num_segments": "1"}))
			if _, err := action(c, "rename", idx, map[string]any{"new_name": "x"}); !errors.Is(err, driver.ErrUnsupported) {
				t.Fatalf("不支持的动作应 ErrUnsupported：%v", err)
			}
			// 写几篇文档；清空（预览带数量）；reindex（后台任务 ID 在结果里）
			s := openSession(t, c, false)
			mustExec(t, s, "POST _bulk?refresh=true\n{\"index\": {\"_index\": \""+idx+"\"}}\n{\"title\": \"a\"}\n{\"index\": {\"_index\": \""+idx+"\"}}\n{\"title\": \"b\"}")
			plan = run(action(c, "es_reindex", idx, map[string]any{"dest": idx + "-copy"}))
			if plan.Result == nil || plan.Result["task"] == "" {
				t.Fatalf("reindex 的任务 ID 应在结果里：%+v", plan.Result)
			}
			plan, err = action(c, driver.ActTruncate, idx, nil)
			if err != nil || plan.Count == nil || *plan.Count != 2 {
				t.Fatalf("清空的预览应带数量 2：%+v %v", plan, err)
			}
			runPlan(t, plan, nil)
			if n, _ := c.CountData(ctx, driver.DataRequest{Table: idx}); n != 0 {
				t.Fatalf("清空后应没有文档：%d", n)
			}
			// 模板：新建、读取、修改、删除；数据流
			tpl := p + "-ds-t"
			run(design(t, c, "", map[string]any{"kind": "index_template", "name": tpl, "template": map[string]any{
				"index_patterns": []string{p + "-ds*"}, "data_stream": map[string]any{}, "priority": 500,
				"template": map[string]any{"settings": map[string]any{"number_of_replicas": 0}}}}))
			ti, err := c.Collection(ctx, "", DB, "_index_template%2F"+tpl) // 路径参数里的 %2F 由驱动解码
			if err != nil || ti.Kind != "template" || ti.Extra["template_kind"] != "index_template" {
				t.Fatalf("模板结构不对：%+v %v", ti, err)
			}
			run(design(t, c, "_index_template/"+tpl, map[string]any{"template": map[string]any{
				"index_patterns": []string{p + "-ds*"}, "data_stream": map[string]any{}, "priority": 501}}))
			ds := p + "-ds-x"
			mustExec(t, s, "PUT _data_stream/"+ds)
			mustExec(t, s, "POST "+ds+"/_doc?refresh=true\n{\"@timestamp\": \"2026-12-01T00:00:00Z\", \"msg\": \"hi\"}")
			di, err := c.Collection(ctx, "", DB, ds)
			if err != nil || di.Kind != "datastream" || di.Extra["timestamp_field"] != "@timestamp" || di.Stats == nil || di.Stats.Count != 1 {
				t.Fatalf("数据流结构不对：%+v %v", di, err)
			}
			page, err := c.BrowseData(ctx, driver.DataRequest{Table: ds, Limit: 10})
			if err != nil || len(page.Result.Rows) != 1 {
				t.Fatalf("数据流应能浏览：%+v %v", page, err)
			}
			// 对象树：四个分组下能看到这些对象
			found := map[string]bool{}
			for _, g := range []string{groupIndexes, groupDataStreams, groupAliases, groupTemplates} {
				res, err := c.Navigate(ctx, driver.NavRequest{Path: []string{DB, g}, Filter: p})
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range res.Nodes {
					found[g+":"+n.Name] = true
				}
			}
			for _, want := range []string{groupIndexes + ":" + idx, groupDataStreams + ":" + ds, groupAliases + ":" + idx + "-w", groupTemplates + ":" + tpl} {
				if !found[want] {
					t.Fatalf("对象树里没有 %s：%v", want, found)
				}
			}
			res, err := c.Navigate(ctx, driver.NavRequest{Path: []string{DB, groupIndexes}, Filter: p, Limit: 1})
			if err != nil || len(res.Nodes) != 1 || res.NextCursor == "" {
				t.Fatalf("分页不对：%+v %v", res, err)
			}
			comp, err := c.Completion(ctx, "", DB)
			if err != nil || len(comp[idx]) == 0 || len(comp[ds]) == 0 {
				t.Fatalf("补全不对：%v %v", comp[idx], err)
			}
			// 删除：别名、数据流、模板、索引（预览带警告）
			run(action(c, driver.ActDrop, idx+"-w", nil))
			plan, err = action(c, driver.ActDrop, ds, nil)
			if err != nil || !strings.Contains(plan.Steps[0].Text, "_data_stream/"+ds) {
				t.Fatalf("删数据流的预览不对：%+v %v", plan, err)
			}
			runPlan(t, plan, nil)
			run(action(c, driver.ActDrop, "_index_template/"+tpl, nil))
			plan, err = action(c, driver.ActDrop, idx, nil)
			if err != nil || len(plan.Warnings) == 0 {
				t.Fatalf("删索引的预览应有警告：%+v %v", plan, err)
			}
			runPlan(t, plan, nil)
			if _, err := action(c, driver.ActDrop, idx, nil); !errors.Is(err, driver.ErrNotFound) {
				t.Fatalf("删除后再删应 ErrNotFound：%v", err)
			}
			if _, err := action(c, driver.ActDrop, p+"-*", nil); err == nil {
				t.Fatal("不能通配删除")
			}
		})
	}
}

func TestESMonitor(t *testing.T) {
	for _, tg := range esTargets(t) {
		t.Run(tg.name, func(t *testing.T) {
			c := openES(t, tg.params, false)
			ctx := context.Background()
			secs, err := c.MonitorSections(ctx)
			if err != nil || len(secs) != 7 {
				t.Fatalf("分区不对：%v %v", secs, err)
			}
			for _, sec := range secs {
				d, err := c.MonitorData(ctx, sec.ID, map[string]string{"limit": "5"})
				if err != nil {
					t.Fatalf("%s：%v", sec.ID, err)
				}
				switch sec.Kind {
				case driver.MonitorMetrics:
					for _, m := range sec.Metrics {
						if _, ok := d.Values[m.Key]; !ok {
							t.Fatalf("指标 %s 没有值", m.Key)
						}
					}
				case driver.MonitorKV:
					if len(d.Values) == 0 {
						t.Fatalf("%s 没有值", sec.ID)
					}
				case driver.MonitorTable:
					if len(d.Columns) == 0 {
						t.Fatalf("%s 没有列", sec.ID)
					}
				}
			}
			if err := c.MonitorAction(ctx, "processes", "cancel", "nosuchnode:1"); err == nil {
				t.Fatal("取消不存在的任务应报错")
			}
			if err := c.MonitorAction(ctx, "processes", "kill", "x"); !errors.Is(err, driver.ErrUnsupported) {
				t.Fatalf("未知动作应 ErrUnsupported：%v", err)
			}
			// 取消会话：长任务在服务器上被取消
			s := openSession(t, c, false)
			done := make(chan error, 1)
			go func() {
				_, err := s.Exec(ctx, "GET _search\n{\"query\": {\"script\": {\"script\": \"Thread.sleep(10); return true\"}}}", nil, 10)
				done <- err
			}()
			time.Sleep(50 * time.Millisecond)
			_ = s.Cancel(ctx)
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("取消后应尽快返回")
			}
		})
	}
}

func TestESAccounts(t *testing.T) {
	for _, tg := range esTargets(t) {
		t.Run(tg.name, func(t *testing.T) {
			c := openES(t, tg.params, false)
			run := planRunner(t)
			ctx := context.Background()
			if !tg.secured {
				if _, err := c.AccountsInfo(ctx); err == nil || !strings.Contains(err.Error(), "没有开启安全功能") && !strings.Contains(err.Error(), "安全插件") {
					t.Fatalf("没有开启安全功能时应如实报告：%v", err)
				}
				return
			}
			info, err := c.AccountsInfo(ctx)
			if err != nil || len(info.Ops) == 0 || strings.Join(info.Key, ",") != "type,id" {
				t.Fatalf("账号页描述不对：%+v %v", info, err)
			}
			list, err := c.ListAccounts(ctx)
			if err != nil || len(list) == 0 {
				t.Fatal(err)
			}
			hasElastic := false
			for _, a := range list {
				hasElastic = hasElastic || (a["type"] == "user" && (a["id"] == "elastic" || a["id"] == "admin"))
			}
			if !hasElastic {
				t.Fatalf("账号列表里应有内置管理员：%v", list)
			}
			u, role := randName("lemi-u"), randName("lemi-r")
			plan, err := c.PlanAccount(ctx, "readonly", map[string]any{"role": role, "indices": "lemi-*", "username": u, "password": "s3cret-pass-123",
				"api_key_name": "lemi-ro-key", "monitor": true})
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(plan.Texts())
			meta := "view_index_metadata"
			if c.flavor.OpenSearch() {
				meta = "indices:admin/mappings/get"
			}
			if strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), meta) {
				t.Fatalf("预览应打码并包含只读权限：%s", b)
			}
			runPlan(t, plan, nil)
			key, _ := plan.Result["encoded"].(string)
			if !c.flavor.OpenSearch() && key == "" {
				t.Fatalf("新建的只读 API Key 应在结果里：%+v", plan.Result)
			}
			if key != "" {
				// 只读池用只读 Key：能读，写被服务器拒绝
				ro := map[string]any{}
				for k, v := range tg.params {
					ro[k] = v
				}
				ro["ro_api_key"] = key
				rc := openES(t, ro, true)
				if !(&Driver{}).SeparateReadOnlyPool(ro) {
					t.Fatal("填了只读 Key 应单独建池")
				}
				rs, _ := rc.OpenSession(ctx, "ro", driver.SessionOptions{})
				defer rs.Close()
				if !rs.Options().ReadOnly {
					t.Fatal("只读池的会话应是只读的")
				}
				if _, err := rc.BrowseData(ctx, driver.DataRequest{Table: "lemi-*", Limit: 1}); err != nil {
					t.Fatalf("只读 Key 应能读：%v", err)
				}
				resp, err := rc.request(ctx, mustReq(t, "PUT lemi-ro-probe/_doc/1\n{}"))
				if err != nil || resp.Status != 403 {
					t.Fatalf("只读 Key 写入应被服务器拒绝（403）：%v %v", resp, err)
				}
			}
			for _, op := range []struct {
				op string
				p  map[string]any
			}{
				{"password", map[string]any{"type": "user", "id": u, "password": "another-pass-456"}},
				{"set_roles", map[string]any{"type": "user", "id": u, "roles": role}},
				{"disable", map[string]any{"type": "user", "id": u}},
				{"enable", map[string]any{"type": "user", "id": u}},
			} {
				if c.flavor.OpenSearch() && (op.op == "disable" || op.op == "enable") {
					continue
				}
				run(c.PlanAccount(ctx, op.op, op.p))
			}
			if _, err := c.PlanAccount(ctx, "password", map[string]any{"type": "role", "id": role, "password": "x12345678"}); err == nil {
				t.Fatal("不能对角色改口令")
			}
			det, err := c.AccountDetail(ctx, map[string]string{"type": "role", "id": role})
			if err != nil || !strings.Contains(strings.Join(det.Lines, "\n"), "lemi-*") {
				t.Fatalf("角色详情不对：%+v %v", det, err)
			}
			if !c.flavor.OpenSearch() {
				list, _ = c.ListAccounts(ctx)
				for _, a := range list {
					if a["type"] == "api_key" && a["name"] == "lemi-ro-key" && a["status"] == "有效" {
						run(c.PlanAccount(ctx, "invalidate", map[string]any{"type": "api_key", "id": a["id"]}))
					}
				}
			}
			run(c.PlanAccount(ctx, "drop", map[string]any{"type": "user", "id": u}))
			run(c.PlanAccount(ctx, "drop", map[string]any{"type": "role", "id": role}))
		})
	}
}

func mustReq(t *testing.T, stmt string) *esapi.Request {
	t.Helper()
	r, err := ParseRequest(stmt)
	if err != nil {
		t.Fatal(err)
	}
	return &esapi.Request{Method: r.Method, Path: r.Path, Query: r.Values(), Body: r.Body}
}
