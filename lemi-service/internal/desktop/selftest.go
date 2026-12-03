package desktop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/charts"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
	"github.com/LemonITCN/lemi/lemi-service/internal/results"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	_ "modernc.org/sqlite"
)

// selftest.seed（docs/desktop.md §10）：在本机内核里建一个示例 SQLite 库与连接（多种类型的表、外键、视图、触发器、
// 几千行数据），再造一张示例图表、一张 ER 图、一个查询结果、一份报告与一段可回放的智能体对话（不调用模型，直接写进会话存储），
// 并配置一个只用于自测的静态模型供应商（AI 面板显示模型而不是「未配置」），供三端 --selftest 离屏渲染各页面。
// 数据由固定种子生成，每次一样。每调用一次建一套新的数据；自测模型供应商已有时复用。

// SeedResult 是 selftest.seed 的返回。
type SeedResult struct {
	WorkspaceID    string   `json:"workspace_id"`
	ConnectionID   string   `json:"connection_id"`
	SQLiteFileID   string   `json:"sqlite_file_id"`
	Database       string   `json:"db"`
	Tables         []string `json:"tables"`
	Views          []string `json:"views"`
	Triggers       []string `json:"triggers"`
	ResultID       string   `json:"result_id"`
	ChartID        string   `json:"chart_id"`
	DiagramID      string   `json:"diagram_id"`
	ReportID       string   `json:"report_id"`
	ConversationID string   `json:"conversation_id"`
	Rows           int      `json:"rows"`        // 示例库的总行数
	ProviderID     string   `json:"provider_id"` // 自测模型供应商
	ModelRef       string   `json:"model_ref"`   // 自测模型的引用（<供应商 ID>/<模型 ID>）
}

// 自测模型供应商：自定义供应商，地址用保留域名 .invalid（RFC 2606，永远解析不到），手填一个模型、不自动拉取列表，
// 所以列模型不会联网；真有人用它发消息也只会得到「连不上」的错误，不会把任何内容发到外面。
const (
	SelftestLLMBaseURL = "https://llm.invalid"
	SelftestModelID    = "lemi-selftest"
)

// seedModel 配置自测模型供应商（已有同地址的自定义供应商就复用），实例还没有默认模型时把它设为默认。
func (c *Core) seedModel(ctx context.Context, ep *endpoint, t func(cn, en string) string) (providerID, ref string, err error) {
	data, err := c.doJSON(ctx, ep, http.MethodGet, "/api/v1/admin/ai", nil, nil, false)
	if err != nil {
		return "", "", err
	}
	var cur struct {
		Providers []struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			BaseURL string `json:"base_url"`
		} `json:"providers"`
		DefaultModel string `json:"default_model"`
	}
	_ = json.Unmarshal(data, &cur)
	for _, p := range cur.Providers {
		if p.Kind == "custom" && p.BaseURL == SelftestLLMBaseURL {
			providerID = p.ID
			break
		}
	}
	if providerID == "" {
		enabled := true
		data, err = c.doJSON(ctx, ep, http.MethodPost, "/api/v1/admin/ai/providers", nil, map[string]any{
			"kind": "custom", "name": t("自测模型（不会调用）", "Self-test model (never called)"), "base_url": SelftestLLMBaseURL,
			"protocol": "chat-completions", "auto_models": false, "enabled": enabled,
			"models": []map[string]any{{"id": SelftestModelID, "name": t("Lemi 自测模型", "Lemi self-test model"), "context": 128000,
				"max_output": 16000, "vision": false, "efforts": []string{"low", "medium", "high"}}},
		}, false)
		if err != nil {
			return "", "", err
		}
		var out struct {
			Provider struct {
				ID string `json:"id"`
			} `json:"provider"`
		}
		_ = json.Unmarshal(data, &out)
		if providerID = out.Provider.ID; providerID == "" {
			return "", "", Errf(CodeInternal, "建自测模型供应商失败")
		}
	}
	ref = providerID + "/" + SelftestModelID
	if cur.DefaultModel == "" {
		if _, err := c.doJSON(ctx, ep, http.MethodPut, "/api/v1/admin/ai/settings", nil, map[string]any{"default_model": ref}, false); err != nil {
			return "", "", err
		}
	}
	return providerID, ref, nil
}

const seedSchema = `
CREATE TABLE categories (
  id        INTEGER PRIMARY KEY,
  name      TEXT NOT NULL UNIQUE,
  parent_id INTEGER REFERENCES categories(id)
);
CREATE TABLE customers (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  name       TEXT NOT NULL,
  email      TEXT NOT NULL UNIQUE,
  city       TEXT,
  vip        BOOLEAN NOT NULL DEFAULT 0,
  balance    DECIMAL(10,2) NOT NULL DEFAULT 0,
  birthday   DATE,
  created_at DATETIME NOT NULL,
  profile    JSON,
  avatar     BLOB
);
CREATE TABLE products (
  id           INTEGER PRIMARY KEY,
  sku          TEXT NOT NULL UNIQUE,
  name         TEXT NOT NULL,
  category_id  INTEGER NOT NULL REFERENCES categories(id),
  price        REAL NOT NULL CHECK (price >= 0),
  stock        INTEGER NOT NULL DEFAULT 0,
  weight_kg    NUMERIC,
  released_on  DATE,
  tags         TEXT,
  discontinued INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE orders (
  id          INTEGER PRIMARY KEY,
  customer_id INTEGER NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
  status      TEXT NOT NULL CHECK (status IN ('pending','paid','shipped','completed','cancelled','refunded')),
  ordered_at  DATETIME NOT NULL,
  total       DECIMAL(12,2) NOT NULL DEFAULT 0,
  note        TEXT,
  updated_at  DATETIME
);
CREATE INDEX orders_customer ON orders(customer_id);
CREATE INDEX orders_status_time ON orders(status, ordered_at);
CREATE TABLE order_items (
  order_id   INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
  product_id INTEGER NOT NULL REFERENCES products(id),
  qty        INTEGER NOT NULL CHECK (qty > 0),
  unit_price REAL NOT NULL,
  PRIMARY KEY (order_id, product_id)
) WITHOUT ROWID;
CREATE TABLE stock_log (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  product_id INTEGER NOT NULL REFERENCES products(id),
  delta      INTEGER NOT NULL,
  reason     TEXT NOT NULL,
  at         DATETIME NOT NULL DEFAULT '2026-01-01 00:00:00'
);
CREATE TABLE app_settings (
  key   TEXT PRIMARY KEY,
  value TEXT
) WITHOUT ROWID;
CREATE TABLE events_raw (
  payload TEXT,
  received_at DATETIME
);
CREATE VIEW order_summary AS
  SELECT o.id, c.name AS customer, o.status, o.ordered_at, o.total, COUNT(i.product_id) AS items
  FROM orders o JOIN customers c ON c.id = o.customer_id LEFT JOIN order_items i ON i.order_id = o.id
  GROUP BY o.id;
CREATE VIEW monthly_revenue AS
  SELECT strftime('%Y-%m', ordered_at) AS month, COUNT(*) AS orders, ROUND(SUM(total), 2) AS revenue
  FROM orders WHERE status IN ('paid','shipped','completed') GROUP BY month ORDER BY month;
CREATE TRIGGER order_items_stock AFTER INSERT ON order_items BEGIN
  UPDATE products SET stock = stock - NEW.qty WHERE id = NEW.product_id;
  INSERT INTO stock_log (product_id, delta, reason, at) VALUES (NEW.product_id, -NEW.qty, 'order ' || NEW.order_id, (SELECT ordered_at FROM orders WHERE id = NEW.order_id));
END;
CREATE TRIGGER orders_touch AFTER UPDATE OF status ON orders BEGIN
  UPDATE orders SET updated_at = CURRENT_TIMESTAMP WHERE id = NEW.id;
END;
`

var (
	seedTables   = []string{"app_settings", "categories", "customers", "events_raw", "order_items", "orders", "products", "stock_log"}
	seedViews    = []string{"monthly_revenue", "order_summary"}
	seedTriggers = []string{"order_items_stock", "orders_touch"}
)

// buildSampleDB 生成示例库文件，返回总行数。
func buildSampleDB(ctx context.Context, path string) (int, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)&_pragma=journal_mode(DELETE)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, seedSchema); err != nil {
		return 0, fmt.Errorf("建表失败：%w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rng := rand.New(rand.NewPCG(20261202, 7))
	exec := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	cats := []string{"数码 Digital", "家居 Home", "图书 Books", "服饰 Apparel", "食品 Food", "运动 Sports", "办公 Office", "母婴 Baby"}
	for i, n := range cats {
		var parent any
		if i >= 6 {
			parent = 2
		}
		if err := exec(`INSERT INTO categories (id, name, parent_id) VALUES (?,?,?)`, i+1, n, parent); err != nil {
			return 0, err
		}
	}
	first := []string{"张", "王", "李", "赵", "刘", "陈", "杨", "黄", "Smith", "Brown", "Garcia", "Tanaka"}
	given := []string{"伟", "芳", "娜", "敏", "静", "磊", "洋", "勇", "Alex", "Sam", "Yuki", "Maria"}
	cities := []string{"北京", "上海", "广州", "深圳", "杭州", "成都", "Tokyo", "London", "New York", ""}
	const nCustomers, nProducts, nOrders = 400, 120, 2500
	base := time.Date(2025, 1, 1, 8, 0, 0, 0, time.UTC)
	for i := 1; i <= nCustomers; i++ {
		name := first[rng.IntN(len(first))] + given[rng.IntN(len(given))]
		city := cities[rng.IntN(len(cities))]
		var cityV, birthday, profile, avatar any
		if city != "" {
			cityV = city
		}
		if rng.IntN(4) > 0 {
			birthday = time.Date(1960+rng.IntN(45), time.Month(1+rng.IntN(12)), 1+rng.IntN(28), 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		}
		if rng.IntN(3) == 0 {
			b, _ := json.Marshal(map[string]any{"level": rng.IntN(5), "tags": []string{"newsletter", "app"}[:1+rng.IntN(2)], "note": "示例"})
			profile = string(b)
		}
		if rng.IntN(10) == 0 {
			avatar = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, byte(i), byte(i >> 8)}
		}
		created := base.Add(time.Duration(rng.IntN(600*24)) * time.Hour)
		if err := exec(`INSERT INTO customers (name, email, city, vip, balance, birthday, created_at, profile, avatar) VALUES (?,?,?,?,?,?,?,?,?)`,
			name, fmt.Sprintf("user%04d@example.com", i), cityV, rng.IntN(8) == 0, fmt.Sprintf("%.2f", float64(rng.IntN(500000))/100),
			birthday, created.Format("2006-01-02 15:04:05"), profile, avatar); err != nil {
			return 0, err
		}
	}
	prices := make([]float64, nProducts+1)
	for i := 1; i <= nProducts; i++ {
		prices[i] = float64(500+rng.IntN(200000)) / 100
		var weight, tags any
		if rng.IntN(5) > 0 {
			weight = fmt.Sprintf("%.3f", float64(50+rng.IntN(20000))/1000)
		}
		if rng.IntN(2) == 0 {
			tags = []string{"热卖", "新品", "限时", "clearance"}[rng.IntN(4)]
		}
		if err := exec(`INSERT INTO products (id, sku, name, category_id, price, stock, weight_kg, released_on, tags, discontinued) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			i, fmt.Sprintf("SKU-%05d", 10000+i), fmt.Sprintf("示例商品 Product %03d", i), 1+rng.IntN(len(cats)), prices[i], 2000+rng.IntN(3000),
			weight, base.AddDate(0, 0, -rng.IntN(900)).Format("2006-01-02"), tags, rng.IntN(15) == 0); err != nil {
			return 0, err
		}
	}
	statuses := []string{"completed", "completed", "completed", "shipped", "paid", "pending", "cancelled", "refunded"}
	items := 0
	for o := 1; o <= nOrders; o++ {
		at := base.Add(time.Duration(rng.IntN(700*24*60)) * time.Minute)
		st := statuses[rng.IntN(len(statuses))]
		var note any
		if rng.IntN(12) == 0 {
			note = []string{"请尽快发货", "工作日送达", "需要发票", "gift wrap please"}[rng.IntN(4)]
		}
		if err := exec(`INSERT INTO orders (id, customer_id, status, ordered_at, total, note) VALUES (?,?,?,?,0,?)`,
			o, 1+rng.IntN(nCustomers), st, at.Format("2006-01-02 15:04:05"), note); err != nil {
			return 0, err
		}
		n := 1 + rng.IntN(4)
		used := map[int]bool{}
		total := 0.0
		for k := 0; k < n; k++ {
			pid := 1 + rng.IntN(nProducts)
			if used[pid] {
				continue
			}
			used[pid] = true
			qty := 1 + rng.IntN(3)
			if err := exec(`INSERT INTO order_items (order_id, product_id, qty, unit_price) VALUES (?,?,?,?)`, o, pid, qty, prices[pid]); err != nil {
				return 0, err
			}
			total += float64(qty) * prices[pid]
			items++
		}
		if err := exec(`UPDATE orders SET total = ? WHERE id = ?`, fmt.Sprintf("%.2f", total), o); err != nil {
			return 0, err
		}
	}
	for k, v := range map[string]string{"currency": "CNY", "timezone": "Asia/Shanghai", "schema_version": "3", "maintenance": ""} {
		var val any = v
		if v == "" {
			val = nil
		}
		if err := exec(`INSERT INTO app_settings (key, value) VALUES (?,?)`, k, val); err != nil {
			return 0, err
		}
	}
	for i := 0; i < 50; i++ {
		if err := exec(`INSERT INTO events_raw (payload, received_at) VALUES (?,?)`,
			fmt.Sprintf(`{"type":"page_view","path":"/p/%d","ms":%d}`, rng.IntN(500), rng.IntN(3000)), base.Add(time.Duration(i)*time.Hour).Format("2006-01-02 15:04:05")); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	var total int
	for _, t := range seedTables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+t+`"`).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// queryRows 在示例库上跑一个查询，返回与服务端结果编码一致的列与行（数字以字符串传）。
func queryRows(ctx context.Context, path, q string, kinds []string) ([]driver.Column, [][]any, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		return nil, nil, err
	}
	defer db.Close()
	rs, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	defer rs.Close()
	names, _ := rs.Columns()
	cols := make([]driver.Column, len(names))
	for i, n := range names {
		k := "string"
		if i < len(kinds) {
			k = kinds[i]
		}
		typ := map[string]string{"int": "INTEGER", "decimal": "DECIMAL", "string": "TEXT"}[k]
		cols[i] = driver.Column{Name: n, Type: typ, Kind: k}
	}
	var rows [][]any
	for rs.Next() {
		vals := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, nil, err
		}
		row := make([]any, len(vals))
		for i, v := range vals {
			switch x := v.(type) {
			case nil:
				row[i] = nil
			case int64:
				row[i] = strconv.FormatInt(x, 10)
			case float64:
				row[i] = strconv.FormatFloat(x, 'f', 2, 64)
			case []byte:
				row[i] = string(x)
			default:
				row[i] = fmt.Sprint(x)
			}
		}
		rows = append(rows, row)
	}
	return cols, rows, rs.Err()
}

func (c *Core) mSelftestSeed(ctx context.Context, p json.RawMessage) (any, error) {
	k, err := c.kernelReady(ctx, true)
	if err != nil {
		return nil, err
	}
	ep := k.endpoint()
	owner := k.app.LocalOwnerID()
	zh := c.effectiveLang() != "en"
	t := func(cn, en string) string {
		if zh {
			return cn
		}
		return en
	}
	out := SeedResult{Database: "main", Tables: seedTables, Views: seedViews, Triggers: seedTriggers}
	if out.ProviderID, out.ModelRef, err = c.seedModel(ctx, ep, t); err != nil {
		return nil, err
	}

	// 工作空间：本机所有者自己的第一个空间
	data, err := c.doJSON(ctx, ep, http.MethodGet, "/api/v1/workspaces", nil, nil, false)
	if err != nil {
		return nil, err
	}
	var wl struct {
		Workspaces []struct {
			ID     string `json:"id"`
			MyRole string `json:"my_role"`
		} `json:"workspaces"`
	}
	_ = json.Unmarshal(data, &wl)
	for _, w := range wl.Workspaces {
		if w.MyRole == "owner" {
			out.WorkspaceID = w.ID
			break
		}
	}
	if out.WorkspaceID == "" {
		return nil, Errf(CodeInternal, "本机所有者没有自己的工作空间")
	}

	// 示例库：先在临时目录生成，再走上传接口（与界面上传同一套校验与审计）
	tmpDir := filepath.Join(k.app.Cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(tmpDir, "sample-"+ids.New()+".db")
	defer os.Remove(dbPath)
	if out.Rows, err = buildSampleDB(ctx, dbPath); err != nil {
		return nil, Errf(CodeInternal, "生成示例库失败：%v", err)
	}
	statusSQL := "SELECT status, COUNT(*) AS orders, ROUND(SUM(total), 2) AS revenue FROM orders GROUP BY status ORDER BY orders DESC"
	sCols, sRows, err := queryRows(ctx, dbPath, statusSQL, []string{"string", "int", "decimal"})
	if err != nil {
		return nil, err
	}
	monthSQL := "SELECT month, orders, revenue FROM monthly_revenue"
	mCols, mRows, err := queryRows(ctx, dbPath, monthSQL, []string{"string", "int", "decimal"})
	if err != nil {
		return nil, err
	}
	up, err := c.mFileUpload(ctx, mustJSON(map[string]any{"server": LocalID, "path": "/api/v1/workspaces/" + out.WorkspaceID + "/sqlite-files", "file": dbPath}))
	if err != nil {
		return nil, err
	}
	var ur struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
		Ref string `json:"ref"`
	}
	_ = json.Unmarshal(up.(json.RawMessage), &ur)
	if ur.Ref == "" {
		return nil, Errf(CodeInternal, "上传示例库失败")
	}
	out.SQLiteFileID = ur.File.ID
	data, err = c.doJSON(ctx, ep, http.MethodPost, "/api/v1/workspaces/"+out.WorkspaceID+"/connections", nil, map[string]any{
		"name": t("示例库", "Sample database"), "driver": "sqlite", "params": map[string]any{"file": ur.Ref},
		"env": "dev", "color": "#6aa84f", "ai_level": "write_confirm", "notes": t("自测用的示例数据", "Sample data for self tests"),
	}, false)
	if err != nil {
		return nil, err
	}
	var conn struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(data, &conn)
	out.ConnectionID = conn.ID

	// 查询结果、图表与 ER 图
	res := results.New(k.app.Store, k.app.Cfg.Path("results"))
	meta, err := res.SaveRows(ctx, results.Meta{WorkspaceID: out.WorkspaceID, UserID: owner, ConnectionID: conn.ID, Database: "main",
		SQL: statusSQL, Title: t("各状态订单", "Orders by status"), Source: "agent"}, sCols, sRows, false)
	if err != nil {
		return nil, err
	}
	out.ResultID = meta.ID
	ch := charts.New(k.app.Store)
	ds, err := charts.BuildDataset(mCols, mRows, nil)
	if err != nil {
		return nil, err
	}
	ds.RefreshedAt = store.Now()
	chart, err := ch.Create(ctx, out.WorkspaceID, owner, charts.KindECharts, t("月度收入", "Monthly revenue"), charts.Spec{
		Option: map[string]any{
			"title":   map[string]any{"text": t("月度收入", "Monthly revenue")},
			"tooltip": map[string]any{"trigger": "axis"},
			"legend":  map[string]any{},
			"xAxis":   map[string]any{"type": "category"},
			"yAxis":   []any{map[string]any{"type": "value", "name": t("收入", "Revenue")}, map[string]any{"type": "value", "name": t("订单数", "Orders")}},
			"series": []any{
				map[string]any{"type": "bar", "name": t("收入", "Revenue"), "encode": map[string]any{"x": "month", "y": "revenue"}},
				map[string]any{"type": "line", "name": t("订单数", "Orders"), "yAxisIndex": 1, "smooth": true, "encode": map[string]any{"x": "month", "y": "orders"}},
			},
		},
	}, charts.Source{ConnectionID: conn.ID, Database: "main", SQL: monthSQL}, ds)
	if err != nil {
		return nil, err
	}
	out.ChartID = chart.ID
	erd := "erDiagram\n" +
		"  customers ||--o{ orders : places\n" +
		"  orders ||--|{ order_items : contains\n" +
		"  products ||--o{ order_items : \"sold as\"\n" +
		"  categories ||--o{ products : groups\n" +
		"  categories ||--o{ categories : parent\n" +
		"  products ||--o{ stock_log : logs\n" +
		"  customers {\n    INTEGER id PK\n    TEXT name\n    TEXT email\n    DECIMAL balance\n  }\n" +
		"  orders {\n    INTEGER id PK\n    INTEGER customer_id FK\n    TEXT status\n    DECIMAL total\n  }\n" +
		"  order_items {\n    INTEGER order_id PK\n    INTEGER product_id PK\n    INTEGER qty\n  }\n" +
		"  products {\n    INTEGER id PK\n    TEXT sku\n    REAL price\n    INTEGER category_id FK\n  }\n"
	diagram, err := ch.Create(ctx, out.WorkspaceID, owner, charts.KindMermaid, t("示例库 ER 图", "Sample ER diagram"), charts.Spec{Code: erd, Diagram: "er"}, charts.Source{}, nil)
	if err != nil {
		return nil, err
	}
	out.DiagramID = diagram.ID

	// 报告（走接口，保存时做快照）
	body := t("## 订单概况\n\n示例库里的订单按状态汇总如下，已完成的订单占大多数。\n\n", "## Orders overview\n\nOrders in the sample database grouped by status; most of them are completed.\n\n") +
		"```lemi-table " + out.ResultID + "\n" + t("各状态订单数与收入", "Orders and revenue by status") + "\n```\n\n" +
		t("### 月度趋势\n\n", "### Monthly trend\n\n") + "```lemi-chart " + out.ChartID + "```\n\n" +
		t("### 数据模型\n\n", "### Data model\n\n") + "```lemi-diagram " + out.DiagramID + "```\n\n" +
		t("| 指标 | 说明 |\n|---|---|\n| 收入 | 已付款、已发货、已完成订单的金额 |\n| 订单数 | 同期订单数量 |\n\n> 数据为固定种子生成的示例数据。\n",
			"| Metric | Meaning |\n|---|---|\n| Revenue | Amount of paid, shipped and completed orders |\n| Orders | Number of orders in the period |\n\n> Generated sample data with a fixed seed.\n")
	data, err = c.doJSON(ctx, ep, http.MethodPost, "/api/v1/workspaces/"+out.WorkspaceID+"/reports", nil,
		map[string]any{"title": t("示例报告：订单与收入", "Sample report: orders and revenue"), "body": body}, false)
	if err != nil {
		return nil, err
	}
	var rep struct {
		Report struct {
			ID string `json:"id"`
		} `json:"report"`
	}
	_ = json.Unmarshal(data, &rep)
	out.ReportID = rep.Report.ID

	// 一段可回放的智能体对话（直接写进会话存储，不调用模型）
	if out.ConversationID, err = seedConversation(ctx, k, out, statusSQL, sCols, sRows, len(mRows), zh); err != nil {
		return nil, err
	}
	return out, nil
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// seedConversation 写一段完整的对话：提问 → 计划清单 → 查询（结果表）→ 图表 → 图 → 总结（引用块）。
func seedConversation(ctx context.Context, k *localKernel, s SeedResult, statusSQL string, cols []driver.Column, rows [][]any, chartRows int, zh bool) (string, error) {
	t := func(cn, en string) string {
		if zh {
			return cn
		}
		return en
	}
	owner := k.app.LocalOwnerID()
	now := time.Now()
	ms := now.UnixMilli()
	convID := ids.New()
	todos := []map[string]any{
		{"content": t("统计各状态订单", "Count orders by status"), "status": "completed", "priority": "high"},
		{"content": t("画月度收入图", "Chart monthly revenue"), "status": "completed", "priority": "medium"},
		{"content": t("整理结论", "Write up the findings"), "status": "completed", "priority": "medium"},
	}
	state := map[string]any{"todos": todos, "last_context": 5230, "env": map[string]any{"date": now.Format("2006-01-02"), "mode": "normal"}}
	usage := map[string]any{"input": 18420, "output": 1366, "cache_read": 12800, "cache_write": 2048, "reasoning": 310, "requests": 5}
	sb, _ := json.Marshal(map[string]any{"model": s.ModelRef, "effort": "medium", "mode": "normal"})
	stb, _ := json.Marshal(state)
	ub, _ := json.Marshal(usage)
	if _, err := k.app.Store.Exec(ctx, `INSERT INTO agent_conversations (id, workspace_id, user_id, kind, task_id, parent_id, title, settings, state, usage, system_prompt, created_at, updated_at, archived_at)
		VALUES (?,?,?,'chat','','',?,?,?,?,'',?,?,0)`, convID, s.WorkspaceID, owner, t("订单状态与月度收入", "Orders and monthly revenue"), string(sb), string(stb), string(ub), ms, ms); err != nil {
		return "", err
	}
	type part map[string]any
	// 工具卡片的标题（界面显示 call.title）：按界面语言
	planTitle, queryTitle := t("计划清单", "Plan"), t("执行查询", "Run query")
	chartTitle, diagramTitle := t("生成图表", "Create chart"), t("生成图", "Create diagram")
	sample := make([][]any, 0, len(rows))
	sample = append(sample, rows...)
	call := func(id, name string, args map[string]any, title string) part {
		return part{"type": "tool_call", "call_id": id, "name": name, "args": args, "title": title}
	}
	result := func(id, name, text, title string, data any, dur int64) part {
		return part{"type": "tool_result", "call_id": id, "name": name, "text": text, "title": title, "data": data, "status": "done", "duration": dur}
	}
	meta := func(step int) map[string]any {
		return map[string]any{"model": s.ModelRef, "stop": "tool_use", "step": step, "usage": map[string]any{"input": 3600, "output": 240}}
	}
	msgs := []struct {
		role  string
		parts []part
		meta  any
	}{
		{"user", []part{{"type": "text", "text": t("看看各状态的订单数量和收入，再按月画一张收入趋势图，最后写个简短结论。", "Show order counts and revenue by status, chart monthly revenue, and write a short conclusion.")}}, nil},
		{"assistant", []part{
			{"type": "reasoning", "text": t("先按状态分组统计，再用 monthly_revenue 视图画图。", "Group by status first, then chart the monthly_revenue view.")},
			{"type": "text", "text": t("我先列个计划。", "Let me plan this first.")},
			call("call_1", "todo_write", map[string]any{"todos": todos}, planTitle),
		}, meta(1)},
		{"tool", []part{result("call_1", "todo_write", "ok", planTitle, map[string]any{"todos": todos}, 3)}, nil},
		{"assistant", []part{call("call_2", "run_query", map[string]any{"connection_id": s.ConnectionID, "db": "main", "sql": statusSQL, "title": t("各状态订单", "Orders by status")}, queryTitle)}, meta(2)},
		{"tool", []part{result("call_2", "run_query", results.TextTable(cols, rows, 100), queryTitle, map[string]any{
			"result_id": s.ResultID, "connection_id": s.ConnectionID, "db": "main", "sql": statusSQL, "title": t("各状态订单", "Orders by status"),
			"columns": cols, "rows": sample, "row_count": len(rows), "truncated": false, "duration_ms": 12}, 15)}, nil},
		{"assistant", []part{call("call_3", "create_chart", map[string]any{"sql": "SELECT month, orders, revenue FROM monthly_revenue", "connection_id": s.ConnectionID,
			"title": t("月度收入", "Monthly revenue")}, chartTitle)}, meta(3)},
		{"tool", []part{result("call_3", "create_chart", t("已生成图表 ", "Chart created: ")+s.ChartID, chartTitle, map[string]any{"chart_id": s.ChartID, "title": t("月度收入", "Monthly revenue"), "rows": chartRows}, 21)}, nil},
		{"assistant", []part{call("call_4", "create_diagram", map[string]any{"code": "erDiagram ...", "title": t("示例库 ER 图", "Sample ER diagram")}, diagramTitle)}, meta(4)},
		{"tool", []part{result("call_4", "create_diagram", t("已生成图 ", "Diagram created: ")+s.DiagramID, diagramTitle, map[string]any{"diagram_id": s.DiagramID, "title": t("示例库 ER 图", "Sample ER diagram")}, 4)}, nil},
		{"assistant", []part{{"type": "text", "text": t(
			"**结论**\n\n- 已完成的订单最多，取消与退款合计约占四分之一。\n- 收入按月波动不大，可以对照下图看趋势。\n\n",
			"**Findings**\n\n- Completed orders dominate; cancelled and refunded make up about a quarter.\n- Monthly revenue is fairly steady; see the trend below.\n\n") +
			"```lemi-table " + s.ResultID + "\n" + t("各状态订单数与收入", "Orders and revenue by status") + "\n```\n\n" +
			"```lemi-chart " + s.ChartID + "```\n\n```lemi-diagram " + s.DiagramID + "```\n\n" +
			t("完整的报告已保存为「示例报告：订单与收入」。", "The full write-up is saved as \"Sample report: orders and revenue\".")}},
			map[string]any{"model": s.ModelRef, "stop": "stop", "step": 5, "usage": map[string]any{"input": 4200, "output": 520}}},
	}
	for i, m := range msgs {
		pb, _ := json.Marshal(m.parts)
		mb := []byte("{}")
		if m.meta != nil {
			mb, _ = json.Marshal(m.meta)
		}
		if _, err := k.app.Store.Exec(ctx, `INSERT INTO agent_messages (id, conversation_id, seq, role, parts, meta, created_at) VALUES (?,?,?,?,?,?,?)`,
			ids.New(), convID, i+1, m.role, string(pb), string(mb), ms+int64(i)*1500); err != nil {
			return "", err
		}
	}
	// 一条已结束的运行记录（界面打开会话时看到的是完成状态）
	if _, err := k.app.Store.Exec(ctx, `INSERT INTO agent_runs (id, conversation_id, user_id, status, error, steps, started_at, finished_at) VALUES (?,?,?,'done','',5,?,?)`,
		ids.New(), convID, owner, ms, ms+int64(len(msgs))*1500); err != nil {
		return "", err
	}
	return convID, nil
}
