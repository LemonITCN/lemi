package mongodb

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// FormatVersion 是 .lemimongo 包的格式版本。
const FormatVersion = "lemimongo/1"

// ManifestName 是包清单的文件名（tar 里最后一项）。
const ManifestName = "lemimongo.json"

// CollManifest 是一个集合的文档数与内容哈希。
type CollManifest struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // collection | view | timeseries
	Docs    int64  `json:"docs"`
	Hash    string `json:"hash,omitempty"` // 时序集合与视图没有
	Indexes int    `json:"indexes"`
}

// DBManifest 是一个库。
type DBManifest struct {
	Name        string         `json:"name"`
	Collections []CollManifest `json:"collections"`
}

// Manifest 是包清单。
type Manifest struct {
	Format        string       `json:"format"`
	Tool          string       `json:"tool"`
	ServerVersion string       `json:"server_version,omitempty"`
	CreatedAt     string       `json:"created_at"`
	HashAlgorithm string       `json:"hash_algorithm"`
	Databases     []DBManifest `json:"databases"`
}

// ExportOptions 是导出选项。
type ExportOptions struct {
	Databases     []string
	Tool          string
	ServerVersion string
	// Progress 开始导出一个集合；AddDocs 已导出的文档数增量。
	Progress func(db, coll string)
	AddDocs  func(n int64)
	ReadPref *readpref.ReadPref
	// PartSize NDJSON 每一段的字节上限（默认 16 MB）：tar 的每项要先知道大小，按段缓冲在内存里。
	PartSize int
}

// escapeName 库名、集合名转成 tar 路径的一段（URL 路径转义，开头的点也转义）。
func escapeName(s string) string {
	e := url.PathEscape(s)
	if strings.HasPrefix(e, ".") {
		e = "%2E" + e[1:]
	}
	return e
}

type tarWriter struct {
	tw  *tar.Writer
	now time.Time
}

func (t *tarWriter) file(name string, data []byte) error {
	hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: t.now, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := t.tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := t.tw.Write(data)
	return err
}

// canonical 写成 Extended JSON v2 canonical。
func canonical(v any) ([]byte, error) { return bson.MarshalExtJSON(v, true, false) }

// collInfo 是 listCollections 的一项。
type collInfo struct {
	name    string
	typ     string
	options bson.Raw
}

func listCollections(ctx context.Context, db *mongo.Database) ([]collInfo, error) {
	cur, err := db.ListCollections(ctx, bson.D{}, options.ListCollections().SetAuthorizedCollections(true))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []collInfo
	for cur.Next(ctx) {
		c := collInfo{}
		c.name, _ = cur.Current.Lookup("name").StringValueOK()
		c.typ, _ = cur.Current.Lookup("type").StringValueOK()
		if c.typ == "" {
			c.typ = "collection"
		}
		if v, err := cur.Current.LookupErr("options"); err == nil {
			if d, ok := v.DocumentOK(); ok {
				c.options = append(bson.Raw(nil), d...)
			}
		}
		out = append(out, c)
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// skipCollection 不导出的集合：system.*（视图定义、账号、profiler、服务器端脚本由别的途径重建或不属于库数据）。
func skipCollection(name string) bool { return strings.HasPrefix(name, "system.") }

// Export 把若干个库导出成 .lemimongo 包写到 w。
func Export(ctx context.Context, client *mongo.Client, w io.Writer, opt ExportOptions) (*Manifest, error) {
	if len(opt.Databases) == 0 {
		return nil, errors.New("没有要导出的库")
	}
	partSize := opt.PartSize
	if partSize <= 0 {
		partSize = 16 << 20
	}
	rp := opt.ReadPref
	if rp == nil {
		rp = readpref.Primary()
	}
	tool := opt.Tool
	if tool == "" {
		tool = "lemi-mongo/1"
	}
	tw := &tarWriter{tw: tar.NewWriter(w), now: time.Now().UTC().Truncate(time.Second)}
	man := &Manifest{Format: FormatVersion, Tool: tool, ServerVersion: opt.ServerVersion, CreatedAt: tw.now.Format(time.RFC3339), HashAlgorithm: HashAlgorithm}
	for _, dbName := range opt.Databases {
		db := client.Database(dbName, options.Database().SetReadPreference(rp))
		colls, err := listCollections(ctx, db)
		if err != nil {
			return nil, fmt.Errorf("列出库 %s 的集合失败：%w", dbName, err)
		}
		dm := DBManifest{Name: dbName, Collections: []CollManifest{}}
		// 视图放在最后（导入时视图在集合之后创建）
		sort.SliceStable(colls, func(i, j int) bool { return colls[i].typ != "view" && colls[j].typ == "view" })
		for _, ci := range colls {
			if skipCollection(ci.name) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if opt.Progress != nil {
				opt.Progress(dbName, ci.name)
			}
			cm, err := exportColl(ctx, db, ci, tw, partSize, opt.AddDocs)
			if err != nil {
				return nil, fmt.Errorf("导出 %s.%s 失败：%w", dbName, ci.name, err)
			}
			dm.Collections = append(dm.Collections, cm)
		}
		man.Databases = append(man.Databases, dm)
	}
	mb, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := tw.file(ManifestName, mb); err != nil {
		return nil, err
	}
	if err := tw.tw.Close(); err != nil {
		return nil, err
	}
	return man, nil
}

// collMeta 是集合元数据（写进 meta.json，canonical Extended JSON）。
func collMeta(db, name, typ string, opts bson.Raw, indexes []bson.Raw) bson.D {
	d := bson.D{{Key: "format", Value: FormatVersion}, {Key: "db", Value: db}, {Key: "name", Value: name}, {Key: "type", Value: typ}}
	if opts == nil {
		opts = rawEmpty
	}
	d = append(d, bson.E{Key: "options", Value: opts})
	ix := bson.A{}
	for _, x := range indexes {
		ix = append(ix, x)
	}
	return append(d, bson.E{Key: "indexes", Value: ix})
}

var rawEmpty = bson.Raw{5, 0, 0, 0, 0}

func exportColl(ctx context.Context, db *mongo.Database, ci collInfo, tw *tarWriter, partSize int, addDocs func(int64)) (CollManifest, error) {
	cm := CollManifest{Name: ci.name, Type: ci.typ}
	base := escapeName(db.Name()) + "/" + escapeName(ci.name) + "/"
	var indexes []bson.Raw
	hasIDIndex := false
	if ci.typ != "view" {
		cur, err := db.Collection(ci.name).Indexes().List(ctx)
		if err != nil {
			return cm, err
		}
		for cur.Next(ctx) {
			d := append(bson.Raw(nil), cur.Current...)
			if n, _ := d.Lookup("name").StringValueOK(); n == "_id_" {
				hasIDIndex = true
			}
			indexes = append(indexes, d)
		}
		_ = cur.Close(ctx)
		cm.Indexes = len(indexes)
	}
	meta, err := canonical(collMeta(db.Name(), ci.name, ci.typ, ci.options, indexes))
	if err != nil {
		return cm, err
	}
	if err := tw.file(base+"meta.json", meta); err != nil {
		return cm, err
	}
	if ci.typ == "view" {
		return cm, nil
	}
	fo := options.Find()
	if hasIDIndex && ci.typ == "collection" {
		fo.SetSort(bson.D{{Key: "_id", Value: 1}}).SetHint(bson.D{{Key: "_id", Value: 1}})
	}
	cur, err := db.Collection(ci.name).Find(ctx, bson.D{}, fo)
	if err != nil {
		return cm, err
	}
	defer cur.Close(ctx)
	h := NewHasher()
	var buf bytes.Buffer
	part := 0
	flush := func() error {
		if buf.Len() == 0 {
			return nil
		}
		part++
		if err := tw.file(fmt.Sprintf("%s%06d.ndjson", base, part), buf.Bytes()); err != nil {
			return err
		}
		buf.Reset()
		return nil
	}
	var pending int64
	for cur.Next(ctx) {
		line, err := canonical(cur.Current)
		if err != nil {
			return cm, err
		}
		h.Add(cur.Current)
		if buf.Len() > 0 && buf.Len()+len(line)+1 > partSize {
			if err := flush(); err != nil {
				return cm, err
			}
		}
		buf.Write(line)
		buf.WriteByte('\n')
		pending++
		if pending >= 1000 && addDocs != nil {
			addDocs(pending)
			pending = 0
		}
	}
	if err := cur.Err(); err != nil {
		return cm, err
	}
	if err := flush(); err != nil {
		return cm, err
	}
	if addDocs != nil && pending > 0 {
		addDocs(pending)
	}
	cm.Docs = h.Count()
	if ci.typ == "collection" {
		cm.Hash = h.Sum()
	}
	return cm, nil
}

// Digest 计算一个集合的文档数与内容哈希（还原校验用，任意顺序读）。
func Digest(ctx context.Context, coll *mongo.Collection) (int64, string, error) {
	cur, err := coll.Find(ctx, bson.D{})
	if err != nil {
		return 0, "", err
	}
	defer cur.Close(ctx)
	h := NewHasher()
	for cur.Next(ctx) {
		h.Add(cur.Current)
	}
	return h.Count(), h.Sum(), cur.Err()
}
