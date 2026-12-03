package mongodb

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"hash/crc64"
	"io"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func mustRaw(t testing.TB, v any) bson.Raw {
	t.Helper()
	b, err := bson.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHasherOrderIndependent(t *testing.T) {
	docs := []bson.Raw{mustRaw(t, bson.D{{Key: "_id", Value: 1}}), mustRaw(t, bson.D{{Key: "_id", Value: 2}}), mustRaw(t, bson.D{{Key: "_id", Value: 3}})}
	a, b := NewHasher(), NewHasher()
	for _, d := range docs {
		a.Add(d)
	}
	for i := len(docs) - 1; i >= 0; i-- {
		b.Add(docs[i])
	}
	if a.Sum() != b.Sum() || a.Count() != 3 {
		t.Fatal("哈希应与顺序无关")
	}
	c := NewHasher()
	c.Add(docs[0])
	c.Add(docs[1])
	c.Add(mustRaw(t, bson.D{{Key: "_id", Value: int64(3)}}))
	if c.Sum() == a.Sum() {
		t.Fatal("类型不同（int32 / int64）的文档哈希应不同")
	}
	if len(NewHasher().Sum()) != 64 {
		t.Fatal("哈希长度不对")
	}
}

// randomDoc 随机文档（固定种子可复现），覆盖全部 BSON 类型与嵌套。
func randomDoc(r *rand.Rand, id int, depth int) bson.D {
	d := bson.D{}
	if depth == 0 {
		d = append(d, bson.E{Key: "_id", Value: int64(id)})
	}
	n := 2 + r.Intn(8)
	for i := 0; i < n; i++ {
		k := []string{"a", "b", "名字", "c.d", "$x", "x y", "e"}[r.Intn(7)] + string(rune('A'+i))
		d = append(d, bson.E{Key: k, Value: randomValue(r, depth)})
	}
	return d
}

func randomValue(r *rand.Rand, depth int) any {
	switch r.Intn(22) {
	case 0:
		return int32(r.Int31() - 1<<30)
	case 1:
		return r.Int63() - 1<<62
	case 2:
		return r.NormFloat64() * math.Pow(10, float64(r.Intn(40)-20))
	case 3:
		return []float64{0, math.Copysign(0, -1), math.Inf(1), math.Inf(-1), math.MaxFloat64, math.SmallestNonzeroFloat64, 1e21, 0.1}[r.Intn(8)]
	case 4:
		d, _ := bson.ParseDecimal128([]string{"0", "-0", "1.10", "1E+3", "123456789012345678901234567890.1234", "-1.5E-6143", "NaN", "Infinity"}[r.Intn(8)])
		return d
	case 5:
		b := make([]byte, r.Intn(40))
		r.Read(b)
		return string(bytes.ToValidUTF8(b, []byte("?"))) + "中文😀\n\t\"\\"
	case 6:
		return r.Intn(2) == 0
	case 7:
		return nil
	case 8:
		var id bson.ObjectID
		r.Read(id[:])
		return id
	case 9:
		return bson.DateTime(r.Int63n(1<<45) - 1<<44)
	case 10:
		st := []byte{0, 1, 2, 3, 4, 5, 0x80}[r.Intn(7)]
		b := make([]byte, r.Intn(64))
		if st == 2 && len(b) == 0 {
			// 子类型 2（已废弃）的空二进制在 Go 驱动的 Extended JSON 里不能往返（会多出 4 字节的内部长度），见 docs/drivers/mongodb.md §11.2
			b = make([]byte, 1)
		}
		r.Read(b)
		return bson.Binary{Subtype: st, Data: b}
	case 11:
		return bson.Regex{Pattern: "^a\\d+[x/]", Options: []string{"", "i", "im", "imsx"}[r.Intn(4)]}
	case 12:
		return bson.Timestamp{T: uint32(r.Int31()), I: uint32(r.Int31())}
	case 13:
		return bson.MinKey{}
	case 14:
		return bson.MaxKey{}
	case 15:
		return bson.JavaScript("function(){ return 1 }")
	case 16:
		return bson.Symbol("s")
	case 17:
		var id bson.ObjectID
		r.Read(id[:])
		return bson.DBPointer{DB: "a.b", Pointer: id}
	case 18:
		return bson.CodeWithScope{Code: "x", Scope: bson.D{{Key: "x", Value: int32(1)}}}
	case 19, 20:
		if depth < 3 {
			return randomDoc(r, 0, depth+1)
		}
		return "叶子"
	default:
		if depth < 3 {
			a := bson.A{}
			for i := 0; i < r.Intn(5); i++ {
				a = append(a, randomValue(r, depth+1))
			}
			return a
		}
		return int32(1)
	}
}

// canonical Extended JSON 逐值往返：每篇文档导出再解析回来，BSON 字节完全一致。
func TestCanonicalRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	for i := 0; i < 3000; i++ {
		doc := mustRaw(t, randomDoc(r, i, 0))
		line, err := canonical(doc)
		if err != nil {
			t.Fatal(err)
		}
		var back bson.Raw
		if err := bson.UnmarshalExtJSON(line, true, &back); err != nil {
			t.Fatalf("解析失败：%v\n%s", err, line)
		}
		if !bytes.Equal(back, doc) {
			t.Fatalf("第 %d 篇往返不一致：\n%s\n原 %v\n回 %v", i, line, doc, back)
		}
	}
}

// archive 拼一个 mongodump 归档（与 mongo-tools 的格式相同），用来测试解析。
func archive(t testing.TB, nss map[string][]bson.Raw, order []string, crcs map[string]int64) []byte {
	t.Helper()
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, archiveMagic)
	b.Write(mustRaw(t, bson.D{{Key: "concurrent_collections", Value: int32(4)}, {Key: "version", Value: "0.1"}, {Key: "server_version", Value: "8.0.0"}, {Key: "tool_version", Value: "100.20.1"}}))
	for _, ns := range order {
		db, coll, _ := strings.Cut(ns, ".")
		meta := `{"indexes":[{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}],"collectionName":"` + coll + `","type":"collection","options":{}}`
		b.Write(mustRaw(t, bson.D{{Key: "db", Value: db}, {Key: "collection", Value: coll}, {Key: "metadata", Value: meta}, {Key: "size", Value: int32(0)}, {Key: "type", Value: "collection"}}))
	}
	b.Write([]byte{0xff, 0xff, 0xff, 0xff})
	// 交错写两个命名空间的数据块
	term := []byte{0xff, 0xff, 0xff, 0xff}
	pos := map[string]int{}
	open := ""
	for done := 0; done < len(order); {
		done = 0
		for _, ns := range order {
			docs := nss[ns]
			if pos[ns] >= len(docs) {
				done++
				continue
			}
			db, coll, _ := strings.Cut(ns, ".")
			if open != ns {
				if open != "" {
					b.Write(term)
				}
				b.Write(mustRaw(t, bson.D{{Key: "db", Value: db}, {Key: "collection", Value: coll}, {Key: "EOF", Value: false}, {Key: "CRC", Value: int64(0)}}))
				open = ns
			}
			end := pos[ns] + 2
			if end > len(docs) {
				end = len(docs)
			}
			for _, d := range docs[pos[ns]:end] {
				b.Write(d)
			}
			pos[ns] = end
		}
	}
	if open != "" {
		b.Write(term)
	}
	for _, ns := range order {
		db, coll, _ := strings.Cut(ns, ".")
		crc := crc64.New(crc64.MakeTable(crc64.ECMA))
		for _, d := range nss[ns] {
			crc.Write(d)
		}
		v := int64(crc.Sum64())
		if c, ok := crcs[ns]; ok {
			v = c
		}
		b.Write(mustRaw(t, bson.D{{Key: "db", Value: db}, {Key: "collection", Value: coll}, {Key: "EOF", Value: true}, {Key: "CRC", Value: v}}))
		b.Write(term)
	}
	return b.Bytes()
}

func TestScanArchive(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	nss := map[string][]bson.Raw{}
	order := []string{"app.users", "app.orders", "logs.events"}
	for _, ns := range order {
		for i := 0; i < 5+r.Intn(10); i++ {
			nss[ns] = append(nss[ns], mustRaw(t, randomDoc(r, i, 0)))
		}
	}
	data := archive(t, nss, order, nil)
	sum, err := ScanArchive(bytes.NewReader(data), ArchiveHandler{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ToolVersion != "100.20.1" || len(sum.Namespaces) != 3 {
		t.Fatalf("概况不对：%+v", sum)
	}
	for _, ns := range sum.Namespaces {
		h := NewHasher()
		for _, d := range nss[ns.DB+"."+ns.Coll] {
			h.Add(d)
		}
		if ns.Docs != int64(len(nss[ns.DB+"."+ns.Coll])) || ns.Hash != h.Sum() || !ns.CRCOK {
			t.Fatalf("%s.%s 统计不对：%+v", ns.DB, ns.Coll, ns)
		}
	}
	// CRC 不对时报错
	bad := archive(t, nss, order, map[string]int64{"app.users": 12345})
	if _, err := ScanArchive(bytes.NewReader(bad), ArchiveHandler{}); err == nil || !strings.Contains(err.Error(), "校验和") {
		t.Fatalf("CRC 不对应报错：%v", err)
	}
	// 截断的归档报错
	if _, err := ScanArchive(bytes.NewReader(data[:len(data)-30]), ArchiveHandler{}); err == nil {
		t.Fatal("截断的归档应报错")
	}
	if _, err := ScanArchive(strings.NewReader("not an archive"), ArchiveHandler{}); err == nil {
		t.Fatal("不是归档应报错")
	}
}

// 包的结构：每个集合先 meta 再分段的数据，清单在最后；路径转义。
func TestPackageLayout(t *testing.T) {
	var buf bytes.Buffer
	tw := &tarWriter{tw: tar.NewWriter(&buf), now: time.Unix(0, 0)}
	if err := tw.file(escapeName("a/b")+"/"+escapeName("..x")+"/meta.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	tw.tw.Close()
	tr := tar.NewReader(&buf)
	h, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	if h.Name != "a%2Fb/%2E.x/meta.json" {
		t.Fatalf("路径转义不对：%s", h.Name)
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Fatal("应只有一项")
	}
}
