package lang

import (
	"path"
	"sort"
	"strings"
)

// Elasticsearch：Kibana Dev Tools 格式。一条请求 = 「方法 路径」一行 + 可选的 JSON 体（直到下一个以方法开头的行）；
// 以 # 或 // 开头的行是注释，不算语句。

var esMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "DELETE": true, "HEAD": true, "PATCH": true}

type esReq struct {
	s, e       int // 整条请求（方法行开头到请求体最后一个有效字符）
	ms, me     int // 方法
	ps, pe     int // 路径（含查询串）
	bs, be     int // 请求体（可能为空）
	orphan     bool
	method     string
	pathString string
}

type esDoc struct {
	reqs []esReq
	cmts []span // 请求之间的注释行
}

// parseES 按行扫描：请求体里跟踪括号、字符串（含 """ 三引号）与块注释状态，只有在请求体之外（括号配平）才认方法行。
func parseES(src string) esDoc {
	var d esDoc
	n := len(src)
	depth := 0
	inTriple, inBlock := false, false
	cur := -1
	lastSig := -1 // 当前请求最后一个有效字符之后的位置
	closeReq := func() {
		if cur >= 0 {
			r := &d.reqs[cur]
			if lastSig > r.e {
				r.e = lastSig
			}
			if r.bs >= 0 && lastSig > r.bs {
				r.be = lastSig
			} else {
				r.bs, r.be = r.e, r.e
			}
		}
		cur = -1
		depth = 0
	}
	ls := 0
	for ls <= n {
		le := strings.IndexByte(src[ls:], '\n')
		if le < 0 {
			le = n
		} else {
			le += ls
		}
		line := src[ls:le]
		trim := strings.TrimLeft(line, " \t")
		ind := ls + len(line) - len(trim)
		trimR := strings.TrimRight(trim, " \t\r")
		outside := depth == 0 && !inTriple && !inBlock
		if outside && trimR != "" && (strings.HasPrefix(trimR, "#") || strings.HasPrefix(trimR, "//")) {
			// 注释行（落在请求体中间的，最后会从注释列表里去掉，按请求体着色）
			d.cmts = append(d.cmts, span{ind, ind + len(trimR)})
		} else if outside && trimR != "" && isMethodLine(trimR) {
			closeReq()
			sp := strings.IndexAny(trimR, " \t")
			r := esReq{s: ind, e: ind + len(trimR), ms: ind, me: ind + len(trimR), bs: -1}
			if sp > 0 {
				r.me = ind + sp
				rest := strings.TrimLeft(trimR[sp:], " \t")
				r.ps = ind + len(trimR) - len(rest)
				r.pe = ind + len(trimR)
				r.pathString = rest
			} else {
				r.ps, r.pe = r.e, r.e
			}
			r.method = strings.ToUpper(src[r.ms:r.me])
			d.reqs = append(d.reqs, r)
			cur = len(d.reqs) - 1
			lastSig = r.e
		} else if trimR != "" || !outside {
			if cur < 0 {
				// 方法行之前的内容：单独成一条（执行时报错，不悄悄忽略）
				d.reqs = append(d.reqs, esReq{s: ind, e: ind, orphan: true, bs: ind})
				cur = len(d.reqs) - 1
			}
			r := &d.reqs[cur]
			if r.bs < 0 {
				r.bs = ind
			}
			// 扫描这一行，更新括号与字符串状态，记下最后一个有效字符
			i := ls
			for i < le {
				c := src[i]
				switch {
				case inBlock:
					if strings.HasPrefix(src[i:le], "*/") {
						inBlock = false
						i += 2
						lastSig = i
						continue
					}
				case inTriple:
					if strings.HasPrefix(src[i:le], `"""`) {
						inTriple = false
						i += 3
						lastSig = i
						continue
					}
					lastSig = i + 1
				case c == '"':
					if strings.HasPrefix(src[i:le], `"""`) {
						inTriple = true
						i += 3
						lastSig = i
						continue
					}
					j := i + 1
					for j < le && src[j] != '"' {
						if src[j] == '\\' {
							j++
						}
						j++
					}
					if j < le {
						j++
					}
					if j > le {
						j = le
					}
					i = j
					lastSig = i
					continue
				case c == '/' && i+1 < le && src[i+1] == '/', c == '#':
					i = le
					continue
				case c == '/' && i+1 < le && src[i+1] == '*':
					inBlock = true
					i += 2
					continue
				case c == '{' || c == '[':
					depth++
					lastSig = i + 1
				case c == '}' || c == ']':
					if depth > 0 {
						depth--
					}
					lastSig = i + 1
				case c == ' ' || c == '\t' || c == '\r':
				default:
					lastSig = i + 1
				}
				i++
			}
			if lastSig > r.e {
				r.e = lastSig
			}
		}
		if le >= n {
			break
		}
		ls = le + 1
	}
	closeReq()
	// 注释：只保留不在请求体里的（两个列表都按位置有序，双指针）
	var cm []span
	ri := 0
	for _, c := range d.cmts {
		for ri < len(d.reqs) && d.reqs[ri].e <= c.s {
			ri++
		}
		if ri < len(d.reqs) && c.s > d.reqs[ri].s && c.s < d.reqs[ri].e {
			continue
		}
		cm = append(cm, c)
	}
	d.cmts = cm
	return d
}

func isMethodLine(line string) bool {
	sp := strings.IndexAny(line, " \t")
	w := line
	if sp >= 0 {
		w = line[:sp]
	}
	return esMethods[strings.ToUpper(w)]
}

func esSpans(src string) []span {
	d := parseES(src)
	out := make([]span, 0, len(d.reqs))
	for _, r := range d.reqs {
		out = append(out, span{r.s, r.e})
	}
	return out
}

func esHighlight(src string) []rtok {
	d := parseES(src)
	var out []rtok
	for _, c := range d.cmts {
		out = append(out, rtok{c.s, c.e, TComment})
	}
	for _, r := range d.reqs {
		if !r.orphan {
			out = append(out, rtok{r.ms, r.me, TKeyword})
			out = append(out, esPathTokens(src, r.ps, r.pe)...)
		}
		if r.be > r.bs {
			out = append(out, jsonHighlight(src, r.bs, r.be)...)
		}
	}
	sortRtoks(out)
	return out
}

// esPathTokens 着色路径：/ 分隔，_ 开头的端点为函数色；? 之后 key=value&…。
func esPathTokens(src string, s, e int) []rtok {
	var out []rtok
	q := strings.IndexByte(src[s:e], '?')
	pe := e
	if q >= 0 {
		pe = s + q
	}
	i := s
	for i < pe {
		if src[i] == '/' {
			out = append(out, rtok{i, i + 1, TPunct})
			i++
			continue
		}
		j := i
		for j < pe && src[j] != '/' {
			j++
		}
		typ := TIdent
		if src[i] == '_' {
			typ = TFunction
		}
		out = append(out, rtok{i, j, typ})
		i = j
	}
	if q >= 0 {
		out = append(out, rtok{pe, pe + 1, TPunct})
		i = pe + 1
		for i < e {
			j := i
			for j < e && src[j] != '&' && src[j] != '=' {
				j++
			}
			if j > i {
				out = append(out, rtok{i, j, TField})
			}
			if j < e && src[j] == '=' {
				out = append(out, rtok{j, j + 1, TOperator})
				k := j + 1
				for k < e && src[k] != '&' {
					k++
				}
				if k > j+1 {
					out = append(out, rtok{j + 1, k, TString})
				}
				j = k
			}
			if j < e && src[j] == '&' {
				out = append(out, rtok{j, j + 1, TPunct})
				j++
			}
			i = j
		}
	}
	return out
}

// formatES：方法行规范成「方法 路径」；请求体是单个合法 JSON 时美化（2 空格缩进，对象展开），
// 多个 JSON 值（_bulk 等 NDJSON）、带注释、三引号或不合法时原样保留（只去行尾空白）；注释行保留；请求之间空一行。
func formatES(src string, o FormatOptions) string {
	d := parseES(src)
	type item struct {
		s    int
		text string
		req  bool
	}
	var items []item
	for _, c := range d.cmts {
		items = append(items, item{c.s, src[c.s:c.e], false})
	}
	for _, r := range d.reqs {
		var b strings.Builder
		if !r.orphan {
			b.WriteString(strings.ToUpper(src[r.ms:r.me]))
			if p := strings.TrimSpace(src[r.ps:r.pe]); p != "" {
				b.WriteString(" ")
				b.WriteString(p)
			}
		}
		if r.be > r.bs {
			body := src[r.bs:r.be]
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			if pretty, ok := prettyJSON(body, o.Indent); ok {
				b.WriteString(pretty)
			} else if strings.Contains(body, `"""`) {
				b.WriteString(body) // 三引号字符串里的内容一个字也不动
			} else {
				lines := strings.Split(body, "\n")
				for i, l := range lines {
					if i > 0 {
						b.WriteString("\n")
					}
					b.WriteString(strings.TrimRight(l, " \t\r"))
				}
			}
		}
		items = append(items, item{r.s, b.String(), true})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].s < items[j].s })
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			// 请求之后空一行；注释紧贴后面的内容
			if items[i-1].req {
				b.WriteString("\n\n")
			} else {
				b.WriteString("\n")
			}
		}
		b.WriteString(it.text)
	}
	out := b.String()
	if out != "" && strings.HasSuffix(src, "\n") && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out
}

// ---------- 补全 ----------

var esRootEndpoints = []string{"_search", "_count", "_cat", "_cluster", "_nodes", "_aliases", "_alias", "_mapping",
	"_settings", "_bulk", "_msearch", "_mget", "_sql", "_tasks", "_analyze", "_reindex", "_update_by_query",
	"_delete_by_query", "_index_template", "_component_template", "_template", "_ilm", "_snapshot", "_security",
	"_license", "_stats", "_refresh", "_flush", "_forcemerge", "_data_stream", "_resolve", "_field_caps", "_ingest",
	"_scripts", "_search_shards", "_cache", "_segments", "_recovery", "_shard_stores", "_validate", "_xpack", "_ml",
	"_transform", "_enrich", "_pit", "_async_search"}

var esIndexEndpoints = []string{"_search", "_count", "_doc", "_create", "_update", "_source", "_mapping", "_settings",
	"_alias", "_aliases", "_stats", "_refresh", "_flush", "_forcemerge", "_update_by_query", "_delete_by_query", "_bulk",
	"_mget", "_msearch", "_field_caps", "_validate", "_explain", "_analyze", "_open", "_close", "_rollover", "_shrink",
	"_split", "_clone", "_termvectors", "_segments", "_recovery", "_cache", "_pit", "_block"}

var esCatAPIs = []string{"indices", "health", "nodes", "shards", "aliases", "allocation", "count", "master",
	"segments", "thread_pool", "plugins", "recovery", "templates", "tasks", "fielddata", "pending_tasks", "repositories",
	"snapshots", "nodeattrs", "component_templates", "ml"}

var esClusterAPIs = []string{"health", "state", "stats", "settings", "allocation", "pending_tasks", "reroute"}

var esNodesAPIs = []string{"stats", "info", "hot_threads", "usage", "reload_secure_settings"}

var esQueryParams = []string{"pretty", "format", "v", "h", "s", "help", "refresh", "routing", "size", "from", "q",
	"timeout", "wait_for_status", "wait_for_completion", "filter_path", "human", "error_trace", "conflicts",
	"scroll", "track_total_hits", "expand_wildcards", "ignore_unavailable", "allow_no_indices", "level", "bytes", "time"}

var esSearchRoot = []string{"query", "aggs", "aggregations", "size", "from", "sort", "_source", "track_total_hits",
	"highlight", "post_filter", "script_fields", "fields", "docvalue_fields", "stored_fields", "search_after", "timeout",
	"min_score", "collapse", "suggest", "explain", "version", "seq_no_primary_term", "runtime_mappings", "pit", "knn",
	"rescore", "indices_boost", "terminate_after", "profile"}

var esQueryNames = []string{"match", "match_phrase", "match_phrase_prefix", "multi_match", "match_all", "match_none",
	"bool", "term", "terms", "terms_set", "range", "exists", "prefix", "wildcard", "regexp", "fuzzy", "ids",
	"query_string", "simple_query_string", "boosting", "constant_score", "dis_max", "function_score", "nested",
	"has_child", "has_parent", "parent_id", "geo_distance", "geo_bounding_box", "geo_shape", "script", "script_score",
	"more_like_this", "combined_fields", "intervals", "knn", "rank_feature", "distance_feature", "pinned", "wrapper",
	"percolate", "span_term", "span_near", "span_or", "span_first"}

var esAggTypes = []string{"terms", "avg", "sum", "min", "max", "value_count", "cardinality", "stats", "extended_stats",
	"percentiles", "percentile_ranks", "histogram", "date_histogram", "auto_date_histogram", "range", "date_range",
	"ip_range", "filter", "filters", "nested", "reverse_nested", "top_hits", "top_metrics", "composite",
	"significant_terms", "rare_terms", "multi_terms", "missing", "global", "sampler", "diversified_sampler",
	"geo_bounds", "geo_centroid", "geohash_grid", "geotile_grid", "geo_distance", "bucket_script", "bucket_selector",
	"bucket_sort", "cumulative_sum", "derivative", "moving_fn", "avg_bucket", "max_bucket", "min_bucket", "sum_bucket",
	"stats_bucket", "scripted_metric", "weighted_avg", "boxplot", "median_absolute_deviation", "rate", "string_stats",
	"matrix_stats", "adjacency_matrix", "variable_width_histogram", "aggs", "aggregations", "meta"}

var esKeysByParent = map[string][]string{
	"bool":                {"must", "filter", "should", "must_not", "minimum_should_match", "boost"},
	"multi_match":         {"query", "fields", "type", "operator", "fuzziness", "minimum_should_match", "tie_breaker", "analyzer", "boost"},
	"query_string":        {"query", "fields", "default_field", "default_operator", "analyzer", "lenient", "analyze_wildcard", "boost"},
	"simple_query_string": {"query", "fields", "default_operator", "analyzer", "flags", "lenient", "boost"},
	"exists":              {"field"},
	"ids":                 {"values"},
	"nested":              {"path", "query", "score_mode", "inner_hits", "ignore_unmapped"},
	"function_score":      {"query", "functions", "score_mode", "boost_mode", "min_score", "max_boost", "boost"},
	"constant_score":      {"filter", "boost"},
	"dis_max":             {"queries", "tie_breaker"},
	"has_child":           {"type", "query", "score_mode", "min_children", "max_children", "inner_hits"},
	"has_parent":          {"parent_type", "query", "score", "inner_hits"},
	"boosting":            {"positive", "negative", "negative_boost"},
	"script_score":        {"query", "script", "min_score", "boost"},
	"script":              {"source", "lang", "params", "id"},
	"knn":                 {"field", "query_vector", "k", "num_candidates", "filter", "similarity", "boost"},
	"_source":             {"includes", "excludes"},
	"highlight":           {"fields", "pre_tags", "post_tags", "fragment_size", "number_of_fragments", "type", "require_field_match", "order", "encoder", "boundary_scanner"},
	"mappings":            {"properties", "dynamic", "_source", "_routing", "_meta", "dynamic_templates", "runtime", "date_detection", "numeric_detection"},
	"settings":            {"number_of_shards", "number_of_replicas", "refresh_interval", "analysis", "index", "max_result_window", "max_inner_result_window", "mapping", "codec", "routing", "blocks", "lifecycle", "sort"},
	"analysis":            {"analyzer", "tokenizer", "filter", "char_filter", "normalizer"},
	"source":              {"index", "query", "size", "_source", "remote", "sort"},
	"dest":                {"index", "op_type", "pipeline", "version_type"},
	"collapse":            {"field", "inner_hits", "max_concurrent_group_searches"},
	"add":                 {"index", "alias", "indices", "aliases", "filter", "routing", "is_write_index"},
	"remove":              {"index", "alias", "indices", "aliases"},
	"inner_hits":          {"name", "size", "from", "sort", "_source", "highlight"},
	"suggest":             {"text"},
	"pit":                 {"id", "keep_alive"},
	"template":            {"settings", "mappings", "aliases"},
}

var esFieldOpts = map[string][]string{
	"range":               {"gte", "gt", "lte", "lt", "format", "time_zone", "boost", "relation"},
	"match":               {"query", "operator", "fuzziness", "minimum_should_match", "analyzer", "boost", "zero_terms_query", "lenient", "prefix_length", "max_expansions", "auto_generate_synonyms_phrase_query"},
	"match_phrase":        {"query", "slop", "analyzer", "boost", "zero_terms_query"},
	"match_phrase_prefix": {"query", "slop", "analyzer", "max_expansions", "boost"},
	"term":                {"value", "boost", "case_insensitive"},
	"prefix":              {"value", "boost", "case_insensitive", "rewrite"},
	"wildcard":            {"value", "boost", "case_insensitive", "rewrite"},
	"regexp":              {"value", "flags", "max_determinized_states", "boost", "case_insensitive", "rewrite"},
	"fuzzy":               {"value", "fuzziness", "max_expansions", "prefix_length", "transpositions", "rewrite"},
	"sort":                {"order", "mode", "missing", "unmapped_type", "nested", "numeric_type", "format"},
	"properties":          {"type", "analyzer", "search_analyzer", "fields", "format", "index", "doc_values", "store", "null_value", "copy_to", "ignore_above", "normalizer", "properties", "dynamic", "enabled", "coerce", "scaling_factor", "dims", "similarity", "term_vector", "boost", "eager_global_ordinals", "index_options", "norms", "fielddata"},
}

var esAggParams = map[string][]string{
	"terms":           {"field", "size", "order", "min_doc_count", "missing", "script", "include", "exclude", "shard_size", "show_term_doc_count_error", "execution_hint", "collect_mode"},
	"date_histogram":  {"field", "calendar_interval", "fixed_interval", "format", "time_zone", "offset", "min_doc_count", "extended_bounds", "hard_bounds", "order", "keyed", "missing"},
	"histogram":       {"field", "interval", "min_doc_count", "extended_bounds", "offset", "order", "keyed", "missing"},
	"range":           {"field", "ranges", "keyed", "script"},
	"date_range":      {"field", "ranges", "format", "time_zone", "keyed"},
	"cardinality":     {"field", "precision_threshold", "missing", "script"},
	"percentiles":     {"field", "percents", "keyed", "tdigest", "hdr", "missing", "script"},
	"top_hits":        {"size", "from", "sort", "_source", "highlight"},
	"filters":         {"filters", "other_bucket", "other_bucket_key"},
	"composite":       {"sources", "size", "after"},
	"nested":          {"path"},
	"bucket_script":   {"buckets_path", "script", "gap_policy", "format"},
	"bucket_selector": {"buckets_path", "script", "gap_policy"},
	"bucket_sort":     {"sort", "from", "size", "gap_policy"},
}

var esMetricParams = []string{"field", "script", "missing", "format"}

var esFieldTypes = []string{"text", "keyword", "long", "integer", "short", "byte", "double", "float", "half_float",
	"scaled_float", "unsigned_long", "date", "date_nanos", "boolean", "binary", "object", "nested", "flattened",
	"geo_point", "geo_shape", "ip", "completion", "token_count", "search_as_you_type", "dense_vector", "sparse_vector",
	"rank_feature", "rank_features", "alias", "join", "percolator", "wildcard", "constant_keyword", "version",
	"integer_range", "float_range", "long_range", "double_range", "date_range", "ip_range", "histogram",
	"match_only_text", "point", "shape", "semantic_text"}

var esValueEnums = map[string][]string{
	"order":             {"asc", "desc"},
	"operator":          {"and", "or"},
	"default_operator":  {"AND", "OR"},
	"calendar_interval": {"minute", "hour", "day", "week", "month", "quarter", "year"},
	"dynamic":           {"true", "false", "strict", "runtime"},
	"score_mode":        {"avg", "max", "min", "sum", "none", "multiply", "first"},
	"boost_mode":        {"multiply", "replace", "sum", "avg", "max", "min"},
	"relation":          {"intersects", "contains", "within"},
	"zero_terms_query":  {"none", "all"},
	"op_type":           {"create", "index"},
	"conflicts":         {"abort", "proceed"},
}

// esBodyFrame 是请求体里的括号栈帧。
type esBodyFrame struct {
	kind      byte
	key       string // 这个对象 / 数组是哪个键的值
	expectKey bool
	lastKey   string
}

func esComplete(src string, pos int, schema map[string]any, explicit bool) compResult {
	if pos > len(src) {
		pos = len(src)
	}
	r := compResult{from: pos, to: pos}
	d := parseES(src)
	indices := schemaMap(schema, "tables", "indices")
	aliases := schemaList(schema, "aliases")
	// 光标所在的请求
	ri := -1
	for i, q := range d.reqs {
		if q.s <= pos {
			ri = i
		}
	}
	ls := strings.LastIndexByte(src[:pos], '\n') + 1
	lineToCur := src[ls:pos]
	trimmed := strings.TrimLeft(lineToCur, " \t")
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
		return r
	}
	onMethodLine := ri >= 0 && !d.reqs[ri].orphan && d.reqs[ri].ms >= ls && d.reqs[ri].ms <= pos
	// 光标所在行是不是在请求体里（行首之前的请求体括号没配平）
	inBody := false
	if !onMethodLine && ri >= 0 && d.reqs[ri].bs >= 0 && d.reqs[ri].bs < ls && !d.reqs[ri].orphan {
		inBody = jsonDepth(src, d.reqs[ri].bs, ls) > 0
	}
	if !onMethodLine && !inBody && isLetters(trimmed) {
		// 新的一行：方法
		if trimmed == "" && !explicit {
			return r
		}
		r.from = pos - len(trimmed)
		r.prefix = trimmed
		for _, m := range []string{"GET", "POST", "PUT", "DELETE", "HEAD"} {
			r.add(m, KKeyword, "", "", 0)
		}
		return r
	}
	if ri < 0 {
		return r
	}
	q := d.reqs[ri]
	if onMethodLine {
		if pos <= q.me {
			r.from, r.prefix = q.ms, src[q.ms:pos]
			for _, m := range []string{"GET", "POST", "PUT", "DELETE", "HEAD"} {
				r.add(m, KKeyword, "", "", 0)
			}
			return r
		}
		p := strings.TrimLeft(src[q.me:pos], " \t")
		if i := strings.IndexByte(p, '?'); i >= 0 {
			qs := p[i+1:]
			j := strings.LastIndexAny(qs, "&")
			cur := qs[j+1:]
			if strings.Contains(cur, "=") {
				return r
			}
			r.from = pos - len(cur)
			r.prefix = cur
			for _, k := range esQueryParams {
				r.add(k, KKeyword, "", "", 0)
			}
			return r
		}
		segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
		cur := segs[len(segs)-1]
		r.from = pos - len(cur)
		r.prefix = cur
		if cur == "" && !explicit && !strings.HasSuffix(p, "/") {
			return r
		}
		prev := segs[:len(segs)-1]
		switch {
		case len(prev) == 0:
			for _, k := range sortedKeys(indices) {
				r.add(k, KIndex, "", "", 0)
			}
			for _, a := range aliases {
				r.add(a, KIndex, "alias", "", 0)
			}
			for _, e := range esRootEndpoints {
				r.add(e, KPath, "", "", 1)
			}
		case prev[len(prev)-1] == "_cat":
			for _, e := range esCatAPIs {
				r.add(e, KPath, "", "", 0)
			}
		case prev[len(prev)-1] == "_cluster":
			for _, e := range esClusterAPIs {
				r.add(e, KPath, "", "", 0)
			}
		case prev[len(prev)-1] == "_nodes":
			for _, e := range esNodesAPIs {
				r.add(e, KPath, "", "", 0)
			}
		case len(prev) == 1 && !strings.HasPrefix(prev[0], "_"):
			for _, e := range esIndexEndpoints {
				r.add(e, KPath, "", "", 0)
			}
		}
		return r
	}
	// 请求体
	if q.bs < 0 || pos < q.bs {
		return r
	}
	toks := lexJSONish(src, q.bs, pos)
	var st []esBodyFrame
	inString := false
	for k, t := range toks {
		s := src[t.s:t.e]
		top := len(st) - 1
		last := k == len(toks)-1
		switch t.k {
		case jxComment:
			if last && t.e >= pos {
				return r
			}
		case jxPunct:
			switch s {
			case "{", "[":
				f := esBodyFrame{kind: s[0], expectKey: s == "{"}
				if top >= 0 {
					if st[top].kind == '{' {
						f.key = st[top].lastKey
					} else {
						f.key = st[top].key
					}
				}
				st = append(st, f)
			case "}", "]":
				if top >= 0 {
					st = st[:top]
				}
			case ",":
				if top >= 0 && st[top].kind == '{' {
					st[top].expectKey = true
				}
			case ":":
				if top >= 0 && st[top].kind == '{' {
					st[top].expectKey = false
				}
			}
		case jxString:
			closed := len(s) >= 2 && s[len(s)-1] == '"' && !strings.HasPrefix(s, `"""`)
			if last && (!closed || t.e > pos) {
				inString = true
				r.from = t.s + 1
				r.prefix = src[t.s+1 : pos]
				continue
			}
			if top >= 0 && st[top].kind == '{' && st[top].expectKey && len(s) >= 2 {
				st[top].lastKey = s[1 : len(s)-1]
			}
		case jxOther, jxKeyword, jxNumber:
			if last && t.e == pos {
				r.from = t.s
				r.prefix = s
			}
		}
	}
	if len(st) == 0 {
		return r
	}
	if !inString && r.prefix == "" && !explicit {
		return r
	}
	top := st[len(st)-1]
	fields := esFieldsFor(indices, q.pathString)
	quoted := inString
	addKeys := func(list []string, kind string, group int) {
		for _, k := range list {
			ins := k
			if !quoted {
				ins = "\"" + k + "\""
			}
			r.add(k, kind, "", ins, group)
		}
	}
	if top.kind == '{' && !top.expectKey {
		// 值的位置：枚举值
		if inString {
			if top.lastKey == "type" && len(st) >= 2 && st[len(st)-2].kind == '{' {
				addKeys(esFieldTypes, KValue, 0)
				return r
			}
			if vals, ok := esValueEnums[top.lastKey]; ok {
				addKeys(vals, KValue, 0)
			}
			if top.lastKey == "field" || top.lastKey == "path" || top.lastKey == "default_field" {
				addKeys(fields, KField, 0)
			}
		}
		return r
	}
	if top.kind == '[' {
		if inString && (top.key == "fields" || top.key == "_source" || top.key == "includes" || top.key == "excludes" || top.key == "docvalue_fields" || top.key == "stored_fields") {
			addKeys(fields, KField, 0)
		}
		if inString && top.key == "sort" {
			addKeys(fields, KField, 0)
		}
		return r
	}
	// 键的位置：父键链
	keys := make([]string, 0, len(st))
	for _, f := range st[1:] {
		keys = append(keys, f.key)
	}
	parent := top.key
	gp := ""
	if len(keys) >= 2 {
		gp = keys[len(keys)-2]
	}
	endpoint := esEndpoint(q.pathString)
	switch {
	case len(st) == 1:
		addKeys(esRootKeys(q.method, endpoint), KKeyword, 0)
		if endpoint == "_doc" || endpoint == "_create" || (q.method == "POST" && endpoint == "") {
			addKeys(fields, KField, 0)
		}
	case parent == "query" || parent == "filter" && gp != "aggs" && gp != "aggregations" || parent == "must" || parent == "should" ||
		parent == "must_not" || parent == "post_filter" || parent == "positive" || parent == "negative" || parent == "queries":
		// 查询（bool 的各子句、聚合里的 filter 也是）
		addKeys(esQueryNames, KKeyword, 0)
	case parent == "aggs" || parent == "aggregations":
		// 聚合名由用户起
	case esIsAggName(keys, len(keys)-1):
		addKeys(esAggTypes, KKeyword, 0)
	case gp != "" && esIsAggName(keys, len(keys)-2) && parent != "":
		if p, ok := esAggParams[parent]; ok {
			addKeys(p, KKeyword, 0)
		} else {
			addKeys(esMetricParams, KKeyword, 0)
		}
	case parent == "match" || parent == "match_phrase" || parent == "match_phrase_prefix" || parent == "term" ||
		parent == "terms" || parent == "range" || parent == "prefix" || parent == "wildcard" || parent == "regexp" ||
		parent == "fuzzy" || parent == "geo_distance" || parent == "fields" && gp == "highlight":
		addKeys(fields, KField, 0)
	case gp == "sort" || parent == "sort":
		if parent == "sort" {
			addKeys(fields, KField, 0)
			addKeys([]string{"_score", "_doc"}, KKeyword, 1)
		} else {
			addKeys(esFieldOpts["sort"], KKeyword, 0)
		}
	case gp == "properties":
		addKeys(esFieldOpts["properties"], KKeyword, 0)
	case parent == "properties":
		addKeys(fields, KField, 0)
	case esFieldOpts[gp] != nil && gp != "properties":
		addKeys(esFieldOpts[gp], KKeyword, 0)
	default:
		if list, ok := esKeysByParent[parent]; ok {
			addKeys(list, KKeyword, 0)
		} else if parent == "actions" || gp == "actions" {
			addKeys([]string{"add", "remove", "remove_index"}, KKeyword, 0)
		}
	}
	return r
}

func isLetters(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) {
			return false
		}
	}
	return true
}

// jsonDepth 计算 [from, to) 里 JSON 括号的嵌套深度（跳过字符串与注释）。
func jsonDepth(src string, from, to int) int {
	depth := 0
	for _, t := range lexJSONish(src, from, to) {
		if t.k != jxPunct {
			continue
		}
		switch src[t.s] {
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth
}

// esIsAggName 判断 keys[i] 是不是聚合名（它的父键是 aggs / aggregations）。
func esIsAggName(keys []string, i int) bool {
	return i >= 1 && (keys[i-1] == "aggs" || keys[i-1] == "aggregations")
}

func esEndpoint(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i := len(segs) - 1; i >= 0; i-- {
		if strings.HasPrefix(segs[i], "_") {
			return segs[i]
		}
	}
	return ""
}

func esRootKeys(method, endpoint string) []string {
	switch endpoint {
	case "_search", "_count", "_explain", "_validate", "_async_search", "":
		if endpoint == "" && method == "PUT" {
			return []string{"settings", "mappings", "aliases"}
		}
		if endpoint == "_count" {
			return []string{"query"}
		}
		return esSearchRoot
	case "_update_by_query", "_delete_by_query":
		return []string{"query", "script", "max_docs", "conflicts", "slice"}
	case "_update":
		return []string{"doc", "script", "upsert", "doc_as_upsert", "scripted_upsert", "detect_noop"}
	case "_reindex":
		return []string{"source", "dest", "script", "conflicts", "max_docs"}
	case "_sql":
		return []string{"query", "fetch_size", "filter", "params", "time_zone", "cursor", "columnar"}
	case "_aliases":
		return []string{"actions"}
	case "_mapping":
		return esKeysByParent["mappings"]
	case "_settings":
		return esKeysByParent["settings"]
	case "_index_template", "_component_template", "_template":
		return []string{"index_patterns", "template", "priority", "composed_of", "version", "_meta", "data_stream", "settings", "mappings", "aliases"}
	case "_analyze":
		return []string{"analyzer", "text", "tokenizer", "filter", "char_filter", "field", "explain", "normalizer"}
	case "settings":
		return []string{"persistent", "transient"}
	}
	return esSearchRoot
}

// esFieldsFor 按路径里的索引表达式（逗号分隔、可带 *）取字段；取不到时用全部索引的字段。
func esFieldsFor(indices map[string][]string, p string) []string {
	target := strings.Trim(p, "/")
	if i := strings.IndexAny(target, "/?"); i >= 0 {
		target = target[:i]
	}
	seen := map[string]bool{}
	var out []string
	add := func(list []string) {
		for _, f := range list {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	matched := false
	if target != "" && !strings.HasPrefix(target, "_") {
		for _, pat := range strings.Split(target, ",") {
			for _, name := range sortedKeys(indices) {
				if ok, _ := path.Match(pat, name); ok || pat == name {
					add(indices[name])
					matched = true
				}
			}
		}
	}
	if !matched {
		for _, name := range sortedKeys(indices) {
			add(indices[name])
		}
	}
	return out
}
