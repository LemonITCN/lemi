package elasticsearch

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// 包格式（docs/drivers/elasticsearch.md §11.2）：tar，条目按下面的顺序写入，导入时按顺序流式处理。
//
//	lemies.json                       包头（格式、来源、对象清单、别名、数据流所用的模板）
//	templates/component/<名>.json     组件模板（PUT _component_template 的请求体）
//	templates/index/<名>.json         组合式索引模板
//	templates/legacy/<名>.json        旧版模板
//	indices/<名>/index.json           {settings, mappings, aliases, closed, deferred}
//	indices/<名>/docs-000001.ndjson   每行 {"_id", "_routing"?, "_source"}
//	datastreams/<名>/stream.json      {name, template, timestamp_field, mappings, settings}
//	datastreams/<名>/docs-000001.ndjson
//	summary.json                      每个索引与数据流的文档数与内容哈希、警告（最后写，读到它说明包是完整的）

// Format 是包格式名。
const Format = "lemies/1"

// Tool 是导出器名（写进备份清单）。
const Tool = "lemi-esdump/1"

// Header 是 lemies.json。
type Header struct {
	Format        string    `json:"format"`
	Tool          string    `json:"tool"`
	Source        SourceRef `json:"source"`
	CreatedAt     string    `json:"created_at"`
	HashAlgorithm string    `json:"hash_algorithm"`
	Indices       []string  `json:"indices"`
	DataStreams   []string  `json:"data_streams"`
	Templates     Templates `json:"templates"`
	// Aliases 包里索引上的别名（还原改名时对照检查映射）。
	Aliases []string `json:"aliases,omitempty"`
	// StreamTemplates 每个数据流所用的索引模板（还原时数据流改了名，要让它所用的模板匹配新名称）。
	StreamTemplates map[string]string `json:"stream_templates,omitempty"`
}

// SourceRef 是来源集群。
type SourceRef struct {
	Product     string `json:"product"`
	Version     string `json:"version"`
	ClusterName string `json:"cluster_name,omitempty"`
	ClusterUUID string `json:"cluster_uuid,omitempty"`
}

// Templates 是包里的模板名。
type Templates struct {
	Component []string `json:"component"`
	Index     []string `json:"index"`
	Legacy    []string `json:"legacy"`
}

// IndexDef 是 indices/<名>/index.json。
type IndexDef struct {
	Settings map[string]json.RawMessage `json:"settings"`
	Mappings json.RawMessage            `json:"mappings,omitempty"`
	Aliases  json.RawMessage            `json:"aliases,omitempty"`
	// Deferred 导入完数据后再设的设置（写入阻塞、默认与最终管道）。
	Deferred map[string]json.RawMessage `json:"deferred,omitempty"`
	Closed   bool                       `json:"closed,omitempty"`
	// NoSource 关闭了 _source：只有结构，没有文档。
	NoSource bool `json:"no_source,omitempty"`
}

// StreamDef 是 datastreams/<名>/stream.json。
type StreamDef struct {
	Name           string                     `json:"name"`
	Template       string                     `json:"template"`
	TimestampField string                     `json:"timestamp_field"`
	Mappings       json.RawMessage            `json:"mappings,omitempty"`
	Settings       map[string]json.RawMessage `json:"settings,omitempty"`
}

// Summary 是 summary.json。
type Summary struct {
	Indices     []Counted `json:"indices"`
	DataStreams []Counted `json:"data_streams"`
	Warnings    []string  `json:"warnings,omitempty"`
}

// Counted 是一个索引或数据流的文档数与内容哈希。
type Counted struct {
	Name string `json:"name"`
	Docs int64  `json:"docs"`
	Hash string `json:"hash"`
}

// Line 是 NDJSON 的一行。
type Line struct {
	ID      string          `json:"_id"`
	Routing string          `json:"_routing,omitempty"`
	Source  json.RawMessage `json:"_source"`
}

// encName 名称在包路径里的写法（URL 编码，不会出现 / 与 ..）。
func encName(n string) string { return url.PathEscape(n) }

// decName 读包路径里的名称并校验。
func decName(s string) (string, error) {
	n, err := url.PathUnescape(s)
	if err != nil || n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\\\x00") {
		return "", errors.New("包里的名称不正确：" + s)
	}
	return n, nil
}
