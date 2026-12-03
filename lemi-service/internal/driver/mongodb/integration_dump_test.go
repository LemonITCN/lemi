package mongodb

import (
	"bytes"
	"compress/gzip"
	"io"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// randDoc 随机文档（覆盖全部 BSON 类型与嵌套，固定种子可复现）。
func randDoc(r *rand.Rand, id int) bson.D {
	d := bson.D{{Key: "_id", Value: int64(id)}}
	for i := 0; i < 2+r.Intn(8); i++ {
		d = append(d, bson.E{Key: []string{"a", "名字", "x y", "e"}[r.Intn(4)] + string(rune('A'+i)), Value: randVal(r, 0)})
	}
	return d
}

func randVal(r *rand.Rand, depth int) any {
	switch r.Intn(20) {
	case 0:
		return int32(r.Int31() - 1<<30)
	case 1:
		return r.Int63() - 1<<62
	case 2:
		return r.NormFloat64() * math.Pow(10, float64(r.Intn(30)-15))
	case 3:
		return []float64{0, math.Copysign(0, -1), math.Inf(1), math.Inf(-1), math.MaxFloat64, 1e21, 0.1}[r.Intn(7)]
	case 4:
		d, _ := bson.ParseDecimal128([]string{"0", "1.10", "1E+3", "-123456789012345678901234567890.1234"}[r.Intn(4)])
		return d
	case 5:
		return strings.Repeat("中文😀\"\\\n", r.Intn(4)) + "x"
	case 6:
		return r.Intn(2) == 0
	case 7:
		return nil
	case 8:
		return bson.NewObjectID()
	case 9:
		return bson.DateTime(r.Int63n(1<<44) - 1<<43)
	case 10:
		b := make([]byte, 1+r.Intn(40))
		r.Read(b)
		return bson.Binary{Subtype: []byte{0, 3, 4, 5, 0x80}[r.Intn(5)], Data: b}
	case 11:
		return bson.Regex{Pattern: "^a\\d+", Options: []string{"", "i", "imsx"}[r.Intn(3)]}
	case 12:
		return bson.Timestamp{T: uint32(r.Int31()), I: uint32(r.Int31())}
	case 13:
		return []any{bson.MinKey{}, bson.MaxKey{}}[r.Intn(2)]
	case 14:
		return bson.JavaScript("function(){ return 1 }")
	case 15, 16:
		if depth < 3 {
			return bson.D{{Key: "k", Value: randVal(r, depth+1)}, {Key: "z", Value: randVal(r, depth+1)}}
		}
		return "叶"
	default:
		if depth < 3 {
			return bson.A{randVal(r, depth+1), randVal(r, depth+1)}
		}
		return int32(7)
	}
}

// fillSource 建一个有各种集合的源库：随机文档、大集合、索引、校验规则、固定集合、视图、时序集合。
func fillSource(t *testing.T, c *Conn, db string, big int) {
	t.Helper()
	d := c.client.Database(db)
	r := rand.New(rand.NewSource(1))
	var docs []any
	for i := 0; i < 2000; i++ {
		docs = append(docs, randDoc(r, i))
	}
	if _, err := d.Collection("rand").InsertMany(ctxT(t), docs); err != nil {
		t.Fatal(err)
	}
	d.Collection("rand").Indexes().CreateOne(ctxT(t), mongoIndex(bson.D{{Key: "aA", Value: 1}, {Key: "eB", Value: -1}}, false))
	d.CreateCollection(ctxT(t), "validated", options.CreateCollection().SetValidator(bson.D{{Key: "$jsonSchema", Value: bson.D{{Key: "required", Value: bson.A{"n"}}}}}))
	d.Collection("validated").InsertOne(ctxT(t), bson.D{{Key: "n", Value: 1}})
	// 违反现在的校验规则的旧数据（先关掉校验写进去）
	d.RunCommand(ctxT(t), bson.D{{Key: "collMod", Value: "validated"}, {Key: "validationLevel", Value: "off"}})
	d.Collection("validated").InsertOne(ctxT(t), bson.D{{Key: "bad", Value: true}})
	d.RunCommand(ctxT(t), bson.D{{Key: "collMod", Value: "validated"}, {Key: "validationLevel", Value: "strict"}})
	d.CreateCollection(ctxT(t), "capped", options.CreateCollection().SetCapped(true).SetSizeInBytes(1<<20))
	d.Collection("capped").InsertOne(ctxT(t), bson.D{{Key: "c", Value: 1}})
	d.CreateView(ctxT(t), "view", "rand", bson.A{bson.D{{Key: "$limit", Value: 3}}})
	d.CreateCollection(ctxT(t), "ts", options.CreateCollection().SetTimeSeriesOptions(options.TimeSeries().SetTimeField("t").SetMetaField("m")))
	d.Collection("ts").InsertMany(ctxT(t), []any{bson.D{{Key: "t", Value: bson.NewDateTimeFromTime(time.Unix(1700000000, 0))}, {Key: "m", Value: "a"}, {Key: "v", Value: 1}},
		bson.D{{Key: "t", Value: bson.NewDateTimeFromTime(time.Unix(1700000100, 0))}, {Key: "m", Value: "b"}, {Key: "v", Value: 2}}})
	if big > 0 {
		var bdocs []any
		for i := 0; i < big; i++ {
			bdocs = append(bdocs, bson.D{{Key: "_id", Value: int32(i)}, {Key: "v", Value: strings.Repeat("v", i%50)}, {Key: "n", Value: float64(i) / 3}})
			if len(bdocs) == 10000 {
				d.Collection("big").InsertMany(ctxT(t), bdocs)
				bdocs = bdocs[:0]
			}
		}
		if len(bdocs) > 0 {
			d.Collection("big").InsertMany(ctxT(t), bdocs)
		}
	}
}

// sameDB 两个库的普通集合内容（文档数与哈希）、索引、选项一致。
func sameDB(t *testing.T, c *Conn, a, b string, skipTS bool) {
	t.Helper()
	la, _ := listCollsMap(t, c, a)
	lb, _ := listCollsMap(t, c, b)
	for name, ea := range la {
		eb, ok := lb[name]
		if !ok {
			if skipTS && ea.typ == "timeseries" {
				continue
			}
			t.Errorf("%s 里缺少集合 %s", b, name)
			continue
		}
		if ea.typ != eb.typ {
			t.Errorf("%s 的类型不同：%s / %s", name, ea.typ, eb.typ)
		}
		if ea.typ == "view" || (skipTS && ea.typ == "timeseries") {
			continue
		}
		na, ha, err1 := mdump.Digest(ctxT(t), c.client.Database(a).Collection(name))
		nb, hb, err2 := mdump.Digest(ctxT(t), c.client.Database(b).Collection(name))
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		if na != nb || (ea.typ == "collection" && ha != hb) {
			t.Errorf("%s 的内容不同：%d %s / %d %s", name, na, ha, nb, hb)
		}
		ia := indexNames(t, c, a, name)
		ib := indexNames(t, c, b, name)
		if len(ia) != len(ib) {
			t.Errorf("%s 的索引数不同：%d / %d", name, len(ia), len(ib))
		}
		if !bytes.Equal(stripUUID(ea.options), stripUUID(eb.options)) {
			t.Errorf("%s 的选项不同：%s / %s", name, ea.options, eb.options)
		}
	}
	if len(la) != len(lb) && !skipTS {
		t.Errorf("集合数不同：%d / %d", len(la), len(lb))
	}
}

func stripUUID(r bson.Raw) []byte {
	var d bson.D
	bson.Unmarshal(r, &d)
	b, _ := bson.Marshal(without(d, "uuid"))
	return b
}

func listCollsMap(t *testing.T, c *Conn, db string) (map[string]collEntry, error) {
	t.Helper()
	list, err := c.listColls(ctxT(t), db, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]collEntry{}
	for _, e := range list {
		if !strings.HasPrefix(e.name, "system.") {
			m[e.name] = e
		}
	}
	return m, nil
}

func TestIntegrationLemiDump(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	src := testDB(t, c)
	dst := testDB(t, c) + "_r"
	t.Cleanup(func() { c.client.Database(dst).Drop(ctxT(t)) })
	big := 100000
	if testing.Short() {
		big = 5000
	}
	fillSource(t, c, src, big)
	var buf bytes.Buffer
	var docs int64
	man, err := mdump.Export(ctxT(t), c.client, &buf, mdump.ExportOptions{Databases: []string{src}, AddDocs: func(n int64) { docs += n }, PartSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Databases) != 1 || docs < int64(2000+big) {
		t.Fatalf("清单不对：%+v（%d 篇）", man, docs)
	}
	for _, cm := range man.Databases[0].Collections {
		if cm.Type == "collection" && cm.Hash == "" {
			t.Errorf("%s 没有哈希", cm.Name)
		}
		if cm.Name == "big" && cm.Docs != int64(big) {
			t.Errorf("大集合的文档数不对：%d", cm.Docs)
		}
	}
	res, err := mdump.Import(ctxT(t), c.client, bytes.NewReader(buf.Bytes()), mdump.ImportOptions{Mapping: map[string]string{src: dst}, Drop: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Views != 1 || res.Documents < int64(2000+big) {
		t.Fatalf("导入结果不对：%+v", res)
	}
	sameDB(t, c, src, dst, false)
	// 逐篇比对字节（按 _id）
	cur, _ := c.client.Database(src).Collection("rand").Find(ctxT(t), bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	cur2, _ := c.client.Database(dst).Collection("rand").Find(ctxT(t), bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	for cur.Next(ctxT(t)) {
		if !cur2.Next(ctxT(t)) || !bytes.Equal(cur.Current, cur2.Current) {
			t.Fatalf("文档不一致：\n%s\n%s", cur.Current, cur2.Current)
		}
	}
	// 再导入一次（目标已存在、Drop）：结果相同
	if _, err := mdump.Import(ctxT(t), c.client, bytes.NewReader(buf.Bytes()), mdump.ImportOptions{Mapping: map[string]string{src: dst}, Drop: true}); err != nil {
		t.Fatal(err)
	}
	sameDB(t, c, src, dst, false)
	// 截断的包报错
	if _, err := mdump.Import(ctxT(t), c.client, bytes.NewReader(buf.Bytes()[:buf.Len()/2]), mdump.ImportOptions{Mapping: map[string]string{src: dst + "x"}, Drop: true}); err == nil {
		t.Fatal("截断的包应报错")
	}
	c.client.Database(dst + "x").Drop(ctxT(t))
}

// mongoexport 的输出（relaxed 与 canonical、每行一篇与数组）都能导入，字段顺序保留。
func TestIntegrationImportJSON(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	coll := c.client.Database(db).Collection("j")
	ndjson := `{"_id":{"$oid":"5f1d7f3e1c9d440000a1b2c3"},"z":1,"a":{"$date":"2020-01-01T00:00:00Z"},"n":{"$numberLong":"5"}}
{"_id":2,"z":{"$numberDouble":"1.5"},"a":"x"}
`
	n, err := mdump.ImportJSON(ctxT(t), coll, strings.NewReader("\xef\xbb\xbf"+ndjson), mdump.JSONImportOptions{})
	if err != nil || n != 2 {
		t.Fatalf("NDJSON 导入：%d %v", n, err)
	}
	raw := storedRaw(t, c, db, "j", int32(2))
	if el, _ := raw.Elements(); el[1].Key() != "z" || el[2].Key() != "a" {
		t.Fatalf("字段顺序没有保留：%s", raw)
	}
	n, err = mdump.ImportJSON(ctxT(t), coll, strings.NewReader(`[{"_id": 3, "v": {"$numberInt": "7"}}, {"_id": 4}]`), mdump.JSONImportOptions{})
	if err != nil || n != 2 {
		t.Fatalf("数组导入：%d %v", n, err)
	}
	if _, err := mdump.ImportJSON(ctxT(t), coll, strings.NewReader("{bad json"), mdump.JSONImportOptions{}); err == nil {
		t.Fatal("坏的 JSON 应报错")
	}
}

// 官方工具交叉：mongodump 的归档 → Lemi 解析（文档数与哈希与源库一致）与 Lemi 自己的归档还原；
// Lemi 导出的库用 mongodump 再导一遍，解析结果一致。
func TestIntegrationMongodumpCross(t *testing.T) {
	tools := os.Getenv("LEMI_TEST_MONGO_TOOLS")
	if tools == "" {
		t.Skip("没有设置 LEMI_TEST_MONGO_TOOLS，跳过官方工具交叉测试")
	}
	uri := testURI(t, false)
	c := openConn(t, uri, nil)
	src := testDB(t, c)
	dst := src + "_r"
	t.Cleanup(func() { c.client.Database(dst).Drop(ctxT(t)) })
	fillSource(t, c, src, 20000)
	cmd := exec.Command(filepath.Join(tools, "bin", "mongodump"), "--uri="+uri, "--archive", "--gzip", "--db="+src, "--quiet")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("mongodump 失败：%v %s", err, stderr.String())
	}
	zr, err := gzip.NewReader(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := mdump.ScanArchive(zr, mdump.ArchiveHandler{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ns := range sum.Namespaces {
		if ns.Type != "collection" || strings.HasPrefix(ns.Coll, "system.") {
			continue
		}
		n, h, err := mdump.Digest(ctxT(t), c.client.Database(src).Collection(ns.Coll))
		if err != nil {
			t.Fatal(err)
		}
		if ns.Docs != n || ns.Hash != h || !ns.CRCOK {
			t.Errorf("%s：归档 %d %s，源库 %d %s", ns.Coll, ns.Docs, ns.Hash, n, h)
		}
	}
	zr, _ = gzip.NewReader(bytes.NewReader(out.Bytes()))
	res, err := mdump.RestoreArchive(ctxT(t), c.client, zr, mdump.ImportOptions{Mapping: map[string]string{src: dst}, Drop: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("时序集合应给出警告")
	}
	sameDB(t, c, src, dst, true)
	// mongorestore 还原到另一个库，再比对
	dst2 := src + "_m"
	t.Cleanup(func() { c.client.Database(dst2).Drop(ctxT(t)) })
	rc := exec.Command(filepath.Join(tools, "bin", "mongorestore"), "--uri="+uri, "--archive", "--gzip", "--nsFrom="+src+".*", "--nsTo="+dst2+".*", "--drop", "--bypassDocumentValidation", "--quiet")
	rc.Stdin = bytes.NewReader(out.Bytes())
	var rerr bytes.Buffer
	rc.Stderr = &rerr
	if err := rc.Run(); err != nil {
		t.Fatalf("mongorestore 失败：%v %s", err, rerr.String())
	}
	sameDB(t, c, src, dst2, false)
	_ = io.Discard
}
