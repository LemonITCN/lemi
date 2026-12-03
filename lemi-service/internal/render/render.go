// Package render 是原生客户端的公共引擎入口（docs/desktop.md §8）：图标、颜色表、图表、Mermaid、ER 图、绘制指令转 SVG、
// 报告导出、Markdown、语言服务、表格工具、执行计划与自测样例。凡是逻辑都只在这里写一份，三端界面只照「绘制指令」画、
// 照结构化数据摆原生控件。
//
// 接线（由客户端核心 internal/desktop 负责）：
//   - Methods() 的键就是 RPC 方法名，值直接处理该方法的 params；返回值按 JSON 编码作为 r。
//   - Complete() 是 lang.complete 的纯函数部分：核心按连接缓存补全快照（GET /connections/{cid}/databases/{db}/completion 的返回），
//     再调用它。
//   - SetEnv() 在 core.hello 与 core.set_theme 时调用，记下当前主题与界面字体度量；各方法参数里显式给了 theme 时以参数为准。
//
// 参数不对时返回 *apperr.Error（code = bad_request）；渲染代码出现意外时不会让核心进程崩溃，返回 code = render_failed。
package render

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/chart"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/erd"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/explain"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/grid"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/icons"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/lang"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/markdown"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/mermaid"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/report"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// Method 处理一个 RPC 方法。
type Method = func(ctx context.Context, params json.RawMessage) (any, error)

// ---------- 环境：当前主题与字体度量 ----------

var env = struct {
	sync.RWMutex
	theme string
	lang  string // 界面语言（zh-CN / en）：语句分类原因、报告导出的少量文字
	m     *scene.Metrics
}{theme: "light", lang: "zh-CN", m: scene.DefaultMetrics()}

// SetLang 记下界面语言（zh-CN / en）：客户端核心在启动、core.hello 与改了语言设置后调用。
// 各方法参数里显式给了 lang 时以参数为准。
func SetLang(lang string) {
	l := normUILang(lang)
	if l == "" {
		return
	}
	env.Lock()
	env.lang = l
	env.Unlock()
}

func normUILang(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	switch {
	case l == "":
		return ""
	case strings.HasPrefix(l, "en"):
		return "en"
	case strings.HasPrefix(l, "zh"):
		return "zh-CN"
	}
	return ""
}

// uiLang 取界面语言：参数里给了就用参数，否则用 SetLang 记下的。
func uiLang(param string) string {
	if l := normUILang(param); l != "" {
		return l
	}
	env.RLock()
	defer env.RUnlock()
	return env.lang
}

// SetEnv 记下当前主题（light / dark）与界面字体度量（§4.3 的 metrics）。theme 为空时不改主题；
// metrics 为空或解析失败时保留原来的度量（core.set_theme 可以只换主题）。
func SetEnv(themeName string, metrics json.RawMessage) {
	var m *scene.Metrics
	if len(metrics) > 0 && string(metrics) != "null" {
		if pm, err := scene.ParseMetrics(metrics); err == nil {
			m = pm
		}
	}
	env.Lock()
	defer env.Unlock()
	if t := strings.ToLower(strings.TrimSpace(themeName)); t == "light" || t == "dark" {
		env.theme = t
	}
	if m != nil {
		env.m = m
	}
}

// themeFor 取主题：参数里给了 light / dark 就用它，否则用 SetEnv 记下的；度量总是 SetEnv 的。
func themeFor(name string) *theme.Theme {
	env.RLock()
	t, m := env.theme, env.m
	env.RUnlock()
	if n := strings.ToLower(strings.TrimSpace(name)); n == "light" || n == "dark" {
		t = n
	}
	return theme.Get(t, m)
}

func metrics() *scene.Metrics {
	env.RLock()
	defer env.RUnlock()
	return env.m
}

// ---------- 方法表 ----------

// Methods 返回全部方法：方法名即 RPC 名。
func Methods() map[string]Method {
	m := map[string]Method{
		"core.icons":         coreIcons,
		"core.palette":       corePalette,
		"render.chart":       renderChart,
		"render.chart_svg":   renderChartSVG,
		"render.mermaid":     renderMermaid,
		"render.erd":         renderERD,
		"render.erd_edges":   renderERDEdges,
		"render.erd_svg":     renderERDSVG,
		"render.scene_svg":   renderSceneSVG,
		"render.report_html": renderReportHTML,
		"md.parse":           mdParse,
		"lang.tokens":        langTokens,
		"lang.split":         langSplit,
		"lang.statement_at":  langStatementAt,
		"lang.format":        langFormat,
		"lang.signature":     langSignature,
		"lang.classify":      langClassify,
		"grid.copy":          gridCopy,
		"grid.parse_paste":   gridParsePaste,
		"grid.cell_text":     gridCellText,
		"grid.parse_value":   gridParseValue,
		"grid.changeset":     gridChangeset,
		"explain.parse":      explainParse,
		"selftest.samples":   selftestSamples,
	}
	for name, fn := range m {
		m[name] = guard(name, fn)
	}
	return m
}

// guard 给每个方法加上：已取消的请求直接返回、意外 panic 转成错误（不让核心进程崩溃）。
func guard(name string, fn Method) Method {
	return func(ctx context.Context, params json.RawMessage) (res any, err error) {
		if ctx != nil {
			if e := ctx.Err(); e != nil {
				return nil, &apperr.Error{Status: 499, Code: "canceled", Message: "已取消"}
			}
		}
		defer func() {
			if p := recover(); p != nil {
				res = nil
				stack := string(debug.Stack())
				if len(stack) > 4000 {
					stack = stack[:4000]
				}
				err = &apperr.Error{Status: 500, Code: "render_failed", Message: fmt.Sprintf("%s 处理失败：%v", name, p),
					Extra: map[string]any{"stack": stack}}
			}
		}()
		return fn(ctx, params)
	}
}

func bind(params json.RawMessage, v any) error {
	if len(params) == 0 || string(params) == "null" {
		params = json.RawMessage("{}")
	}
	if err := json.Unmarshal(params, v); err != nil {
		return apperr.Bad("参数格式不对：%s", err.Error())
	}
	return nil
}

type themeParam struct {
	Theme string `json:"theme"`
}

// ---------- core ----------

func coreIcons(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{"icons": icons.All()}, nil
}

func corePalette(_ context.Context, p json.RawMessage) (any, error) {
	var in themeParam
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	return themeFor(in.Theme).Palette(), nil
}

// ---------- 图表 ----------

type chartParams struct {
	Chart  json.RawMessage `json:"chart"`
	Width  float64         `json:"width"`
	Height float64         `json:"height"`
	Theme  string          `json:"theme"`
	State  json.RawMessage `json:"state"`
	Camera *scene.Camera   `json:"camera"`
}

func size(w, h float64) (float64, float64) {
	fix := func(v, def float64) float64 {
		if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return def
		}
		return math.Min(math.Max(v, 40), 10000)
	}
	return fix(w, 640), fix(h, 360)
}

// 图表缓存：同一个图表对象（按内容哈希）只解析一次，3D 拖动时每次请求只重算投影。
var charts = newLRU(32)

func prepareChart(raw json.RawMessage) (*chart.Chart, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, apperr.Bad("缺少 chart")
	}
	key := sha256.Sum256(raw)
	if c, ok := charts.get(key); ok {
		return c.(*chart.Chart), nil
	}
	c, err := chart.Prepare(raw)
	if err != nil {
		return nil, apperr.Bad("图表无法解析：%s", err.Error())
	}
	charts.put(key, c)
	return c, nil
}

// parseState 解析界面带回的状态：acts 数组（按点击顺序），或 {"acts": [...]}。
func parseState(raw json.RawMessage) (chart.State, error) {
	var st chart.State
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return st, nil
	}
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &st.Acts); err != nil {
			return st, apperr.Bad("state 格式不对：%s", err.Error())
		}
		return st, nil
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, apperr.Bad("state 格式不对：%s", err.Error())
	}
	return st, nil
}

// chartKind 读出 chart 对象的 kind 与（Mermaid 时的）code。
func chartKind(raw json.RawMessage) (string, string) {
	var k struct {
		Kind string `json:"kind"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &k)
	return k.Kind, k.Code
}

func renderChart(_ context.Context, p json.RawMessage) (any, error) {
	var in chartParams
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	th := themeFor(in.Theme)
	w, h := size(in.Width, in.Height)
	if kind, code := chartKind(in.Chart); kind == "mermaid" {
		sc, _ := mermaid.Render(code, th, w)
		return map[string]any{"scene": sc}, nil
	}
	st, err := parseState(in.State)
	if err != nil {
		return nil, err
	}
	c, err := prepareChart(in.Chart)
	if err != nil {
		return nil, err
	}
	return map[string]any{"scene": c.Render(w, h, th, st, in.Camera)}, nil
}

func renderChartSVG(_ context.Context, p json.RawMessage) (any, error) {
	var in chartParams
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	th := themeFor(in.Theme)
	w, h := size(in.Width, in.Height)
	if kind, code := chartKind(in.Chart); kind == "mermaid" {
		return map[string]any{"svg": mermaid.SVG(code, th, "")}, nil
	}
	c, err := prepareChart(in.Chart)
	if err != nil {
		return nil, err
	}
	sc := c.Render(w, h, th, chart.State{}, in.Camera)
	sc.Bg = th.Bg
	return map[string]any{"svg": scene.SVG(sc, th.M, scene.SVGOptions{})}, nil
}

// ---------- Mermaid 与 ER 图 ----------

func renderMermaid(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Code     string  `json:"code"`
		Theme    string  `json:"theme"`
		MaxWidth float64 `json:"max_width"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	sc, e := mermaid.Render(in.Code, themeFor(in.Theme), in.MaxWidth)
	out := map[string]any{"scene": sc, "w": sc.W, "h": sc.H}
	if e != nil {
		out["error"] = e
	}
	return out, nil
}

type erdParams struct {
	erd.Request
	Theme string `json:"theme"`
}

func bindERD(p json.RawMessage) (erd.Request, *theme.Theme, error) {
	in := erdParams{Request: erd.Request{Options: erd.Options{ShowTypes: true}}} // 没给 options 时显示类型
	if err := bind(p, &in); err != nil {
		return erd.Request{}, nil, err
	}
	if len(in.Tables) > 5000 {
		return erd.Request{}, nil, apperr.Bad("表太多（最多 5000 张）")
	}
	return in.Request, themeFor(in.Theme), nil
}

func renderERD(_ context.Context, p json.RawMessage) (any, error) {
	req, th, err := bindERD(p)
	if err != nil {
		return nil, err
	}
	return erd.Render(req, th), nil
}

func renderERDEdges(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Nodes map[string][4]float64 `json:"nodes"`
		FKs   []erd.FK              `json:"fks"`
		Theme string                `json:"theme"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	return map[string]any{"scene": erd.Edges(in.Nodes, in.FKs, themeFor(in.Theme))}, nil
}

func renderERDSVG(_ context.Context, p json.RawMessage) (any, error) {
	req, th, err := bindERD(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"svg": erd.SVG(req, th, "")}, nil
}

func renderSceneSVG(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Scene *scene.Scene `json:"scene"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.Scene == nil {
		return nil, apperr.Bad("缺少 scene")
	}
	return map[string]any{"svg": scene.SVG(in.Scene, metrics(), scene.SVGOptions{})}, nil
}

func renderReportHTML(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Report json.RawMessage `json:"report"`
		Theme  string          `json:"theme"`
		Lang   string          `json:"lang"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if len(in.Report) == 0 || string(in.Report) == "null" {
		return nil, apperr.Bad("缺少 report")
	}
	r, err := report.Decode(in.Report)
	if err != nil {
		return nil, apperr.Bad("%s", err.Error())
	}
	return map[string]any{"html": report.HTML(r, themeFor(in.Theme), uiLang(in.Lang), time.Local)}, nil
}

// ---------- Markdown ----------

// fenceLang 把代码块的语言名换成 lang 包的语言（未知的返回空，不着色）。
func fenceLang(l string) string {
	switch strings.ToLower(strings.TrimSpace(l)) {
	case "sql", "mysql", "mariadb":
		return lang.LangMySQL
	case "sqlite", "sqlite3":
		return lang.LangSQLite
	case "postgres", "postgresql", "pg", "pgsql", "psql", "plpgsql":
		return lang.LangPostgres
	case "mongo", "mongodb", "mongosh", "js", "javascript":
		return lang.LangMongo
	case "redis", "redis-cli":
		return lang.LangRedis
	case "es", "elasticsearch", "opensearch", "kibana":
		return lang.LangES
	case "json", "jsonc", "json5":
		return lang.LangJSON
	case "sql:mysql", "sql:sqlite", "sql:postgres":
		return strings.ToLower(l)
	}
	return ""
}

func mdParse(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Text       string `json:"text"`
		LangTokens *bool  `json:"lang_tokens"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	var hl markdown.Highlighter
	if in.LangTokens == nil || *in.LangTokens {
		hl = func(l, code string) any {
			ll := fenceLang(l)
			if ll == "" {
				return nil
			}
			if t := lang.Tokens(ll, code, -1, -1); len(t) > 0 {
				return t
			}
			return nil
		}
	}
	return map[string]any{"blocks": markdown.Parse(in.Text, hl)}, nil
}

// ---------- 语言服务 ----------

type langParams struct {
	Language string `json:"language"`
	Lang     string `json:"lang"` // 界面语言（lang.classify 的原因用），缺省取 SetLang
	Text     string `json:"text"`
	Pos      *int   `json:"pos"`
	From     *int   `json:"from"`
	To       *int   `json:"to"`
}

func bindLang(p json.RawMessage) (langParams, error) {
	var in langParams
	if err := bind(p, &in); err != nil {
		return in, err
	}
	if strings.TrimSpace(in.Language) == "" {
		return in, apperr.Bad("缺少 language")
	}
	return in, nil
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func langTokens(_ context.Context, p json.RawMessage) (any, error) {
	in, err := bindLang(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tokens": lang.Tokens(in.Language, in.Text, intOr(in.From, -1), intOr(in.To, -1))}, nil
}

func langSplit(_ context.Context, p json.RawMessage) (any, error) {
	in, err := bindLang(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"statements": lang.Split(in.Language, in.Text)}, nil
}

func langStatementAt(_ context.Context, p json.RawMessage) (any, error) {
	in, err := bindLang(p)
	if err != nil {
		return nil, err
	}
	pos := intOr(in.Pos, 0)
	s, e, ok := lang.StatementAt(in.Language, in.Text, pos)
	if !ok {
		return map[string]any{"start": pos, "end": pos, "found": false}, nil
	}
	return map[string]any{"start": s, "end": e, "found": true}, nil
}

func langFormat(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Language string `json:"language"`
		Text     string `json:"text"`
		lang.FormatOptions
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	out, err := lang.Format(in.Language, in.Text, in.FormatOptions)
	if err != nil {
		return nil, apperr.Bad("%s", err.Error())
	}
	return map[string]any{"text": out}, nil
}

func langSignature(_ context.Context, p json.RawMessage) (any, error) {
	in, err := bindLang(p)
	if err != nil {
		return nil, err
	}
	return lang.SignatureAt(in.Language, in.Text, intOr(in.Pos, 0)), nil
}

func langClassify(_ context.Context, p json.RawMessage) (any, error) {
	in, err := bindLang(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"statements": lang.Classify(in.Language, in.Text, uiLang(in.Lang))}, nil
}

// Complete 是 lang.complete 的纯函数部分（docs/desktop.md §8.8）：schema 是补全快照
// （关系库为 GET /connections/{cid}/databases/{db}/completion 的返回 {"tables": {表: [列]}}；Mongo、ES、Redis 的格式见 §8.8）。
// 返回 {from, to, items}（*lang.Completion 的 JSON）。界面只在输入标识符字符、点号或手动触发时请求，所以总是按「手动触发」给出结果。
func Complete(language, text string, pos int, schema map[string]any) (res any, err error) {
	defer func() {
		if p := recover(); p != nil {
			res = nil
			err = &apperr.Error{Status: 500, Code: "render_failed", Message: fmt.Sprintf("lang.complete 处理失败：%v", p)}
		}
	}()
	if strings.TrimSpace(language) == "" {
		return nil, apperr.Bad("缺少 language")
	}
	c := lang.Complete(language, text, pos, schema, true)
	return &c, nil
}

// ---------- 表格工具 ----------

func gridCopy(_ context.Context, p json.RawMessage) (any, error) {
	var in grid.CopyRequest
	if err := grid.Decode(nonEmpty(p), &in); err != nil {
		return nil, err
	}
	s, err := grid.Copy(in)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": s}, nil
}

func nonEmpty(p json.RawMessage) json.RawMessage {
	if len(p) == 0 || string(p) == "null" {
		return json.RawMessage("{}")
	}
	return p
}

func gridParsePaste(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Text string `json:"text"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	rows := grid.ParsePaste(in.Text)
	if rows == nil {
		rows = [][]string{}
	}
	return map[string]any{"rows": rows}, nil
}

func gridCellText(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Value any    `json:"value"`
		Kind  string `json:"kind"`
	}
	if err := grid.Decode(nonEmpty(p), &in); err != nil {
		return nil, err
	}
	return grid.Cell(in.Value, in.Kind), nil
}

func gridParseValue(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Text     string `json:"text"`
		Kind     string `json:"kind"`
		Nullable bool   `json:"nullable"`
		Orig     any    `json:"orig"`
	}
	if err := grid.Decode(nonEmpty(p), &in); err != nil {
		return nil, err
	}
	v, err := grid.ParseValue(in.Text, in.Kind, in.Nullable, in.Orig)
	if err != nil {
		return nil, err
	}
	return map[string]any{"value": v}, nil
}

func gridChangeset(_ context.Context, p json.RawMessage) (any, error) {
	req, err := grid.DecodeChangeset(nonEmpty(p))
	if err != nil {
		return nil, err
	}
	return grid.Changeset(req)
}

// ---------- 执行计划与自测 ----------

func explainParse(_ context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Language string          `json:"language"`
		Format   string          `json:"format"`
		Plan     json.RawMessage `json:"plan"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	return explain.Parse(in.Language, in.Format, in.Plan), nil
}

func selftestSamples(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{
		"charts":   chart.Samples(),
		"mermaid":  mermaid.Samples(),
		"markdown": markdown.Sample(),
		"erd":      erd.Samples(),
	}, nil
}

// ---------- 小型 LRU ----------

type lru struct {
	mu  sync.Mutex
	max int
	ll  *list.List
	m   map[[32]byte]*list.Element
}

type lruEntry struct {
	k [32]byte
	v any
}

func newLRU(n int) *lru { return &lru{max: n, ll: list.New(), m: map[[32]byte]*list.Element{}} }

func (c *lru) get(k [32]byte) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*lruEntry).v, true
	}
	return nil, false
}

func (c *lru) put(k [32]byte, v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		e.Value.(*lruEntry).v = v
		c.ll.MoveToFront(e)
		return
	}
	c.m[k] = c.ll.PushFront(&lruEntry{k: k, v: v})
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.m, last.Value.(*lruEntry).k)
	}
}
