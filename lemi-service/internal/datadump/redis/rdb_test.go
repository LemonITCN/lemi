package redis

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

func TestLZF(t *testing.T) {
	// 字面量 "abc" + 回溯复制 6 个字节（从 3 个字节之前开始）
	in := []byte{2, 'a', 'b', 'c', (6-2)<<5 | 0, 2}
	out, err := lzfDecompress(in, 9)
	if err != nil || string(out) != "abcabcabc" {
		t.Fatalf("LZF：%q %v", out, err)
	}
	if _, err := lzfDecompress([]byte{5, 'a'}, 6); err == nil {
		t.Fatal("不完整的数据应报错")
	}
	if _, err := lzfDecompress([]byte{0x20, 9}, 3); err == nil {
		t.Fatal("越界的回溯应报错")
	}
}

// buildListpack 生成 listpack（只用字符串编码与 7 位整数，足够测试解析）。
func buildListpack(items ...any) []byte {
	var body bytes.Buffer
	for _, it := range items {
		start := body.Len()
		switch v := it.(type) {
		case int:
			switch {
			case v >= 0 && v < 128:
				body.WriteByte(byte(v))
			case v >= -4096 && v < 4096:
				u := uint16(v) & 0x1fff
				body.WriteByte(0xc0 | byte(u>>8))
				body.WriteByte(byte(u))
			default:
				body.WriteByte(0xf3)
				var b [4]byte
				binary.LittleEndian.PutUint32(b[:], uint32(int32(v)))
				body.Write(b[:])
			}
		case string:
			if len(v) < 64 {
				body.WriteByte(0x80 | byte(len(v)))
			} else {
				body.WriteByte(0xe0 | byte(len(v)>>8))
				body.WriteByte(byte(len(v)))
			}
			body.WriteString(v)
		}
		l := body.Len() - start
		if l < 128 {
			body.WriteByte(byte(l))
		} else {
			body.WriteByte(byte(l >> 7))
			body.WriteByte(byte(l&127) | 128)
		}
	}
	body.WriteByte(0xff)
	out := make([]byte, 6, 6+body.Len())
	binary.LittleEndian.PutUint32(out, uint32(6+body.Len()))
	binary.LittleEndian.PutUint16(out[4:], uint16(len(items)))
	return append(out, body.Bytes()...)
}

func TestListpack(t *testing.T) {
	long := strings.Repeat("x", 200)
	lp := buildListpack("a", 7, -5, 100000, long, "")
	items, err := listpackEntries(lp)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, it := range items {
		got = append(got, string(it))
	}
	want := []string{"a", "7", "-5", "100000", long, ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("listpack：%q", got)
	}
	if _, err := listpackEntries(lp[:10]); err == nil {
		t.Fatal("截断的 listpack 应报错")
	}
}

func TestZiplistAndIntset(t *testing.T) {
	// ziplist：头 10 字节 + 条目（prevlen、编码、数据）+ 结尾 0xff
	z := []byte{0, 0, 0, 0, 0, 0, 0, 0, 3, 0}
	z = append(z, 0, 0x02, 'h', 'i')         // 6 位长度字符串
	z = append(z, 4, 0xfe, 0xf9)             // int8 -7
	z = append(z, 3, 0xf5)                   // 4 位立即数 4
	z = append(z, 2, 0xc0, 0x39, 0x30)       // int16 12345
	z = append(z, 4, 0xf0, 0xff, 0xff, 0x7f) // int24 8388607
	z = append(z, 0xff)
	items, err := ziplistEntries(z)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, it := range items {
		got = append(got, string(it))
	}
	if strings.Join(got, ",") != "hi,-7,4,12345,8388607" {
		t.Fatalf("ziplist：%v", got)
	}
	is := []byte{2, 0, 0, 0, 3, 0, 0, 0}
	for _, v := range []int16{-1, 2, 300} {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], uint16(v))
		is = append(is, b[:]...)
	}
	set, err := intsetEntries(is)
	if err != nil || len(set) != 3 || string(set[0]) != "-1" || string(set[2]) != "300" {
		t.Fatalf("intset：%q %v", set, err)
	}
}

func TestModuleName(t *testing.T) {
	// 按 RedisModule_CreateDataType 的编码方式拼一个 ID：9 个字符各 6 位，低 10 位是编码版本
	name := "ReJSON-RL"
	var id uint64
	for _, c := range []byte(name) {
		id = id<<6 | uint64(strings.IndexByte(moduleCharset, c))
	}
	id = id<<10 | 3
	if got := moduleName(id); got != name {
		t.Fatalf("模块名：%s", got)
	}
}

func TestDigestOrderIndependent(t *testing.T) {
	a := ValueDigest(&Value{Type: "set", Set: [][]byte{[]byte("x"), []byte("y")}}, nil, false)
	b := ValueDigest(&Value{Type: "set", Set: [][]byte{[]byte("y"), []byte("x")}}, nil, false)
	if a != b {
		t.Fatal("集合的摘要不应受顺序影响")
	}
	if ValueDigest(&Value{Type: "list", List: [][]byte{[]byte("x"), []byte("y")}}, nil, false) ==
		ValueDigest(&Value{Type: "list", List: [][]byte{[]byte("y"), []byte("x")}}, nil, false) {
		t.Fatal("列表的摘要应受顺序影响")
	}
	if ValueDigest(&Value{Type: "string", Str: []byte("a")}, nil, true) == ValueDigest(&Value{Type: "string", Str: []byte("a")}, nil, false) {
		t.Fatal("有没有 TTL 应影响摘要")
	}
	z1 := ValueDigest(&Value{Type: "zset", ZSet: []ZMember{{[]byte("m"), math.Inf(1)}}}, nil, false)
	z2 := ValueDigest(&Value{Type: "zset", ZSet: []ZMember{{[]byte("m"), math.Inf(1)}}}, nil, false)
	if z1 != z2 {
		t.Fatal("同样的值摘要应相同")
	}
	var s1, s2 SumHash
	d := [32]byte{1}
	s1.Add([]byte("a"), d)
	s1.Add([]byte("b"), d)
	s2.Add([]byte("b"), d)
	s2.Add([]byte("a"), d)
	if s1.Hex() != s2.Hex() || s1.Count() != 2 {
		t.Fatal("库哈希应与顺序无关")
	}
	if string(canonicalJSON(`{"b": 1, "a": [1.50, 12345678901234567890]}`)) != `{"a":[1.50,12345678901234567890],"b":1}` {
		t.Fatalf("JSON 规范化：%s", canonicalJSON(`{"b": 1, "a": [1.50, 12345678901234567890]}`))
	}
}

func TestDecodeErrors(t *testing.T) {
	if _, err := DecodeDump([]byte{1, 2}); err == nil {
		t.Fatal("太短的负载应报错")
	}
	// 未知类型
	p := append([]byte{99, 0}, make([]byte, 10)...)
	if _, err := DecodeDump(p); err == nil {
		t.Fatal("未知类型应报错")
	}
	// 字符串：长度 3 + "abc" + 版本 11 + 8 字节 CRC
	p = append([]byte{0, 3, 'a', 'b', 'c', 11, 0}, make([]byte, 8)...)
	v, err := DecodeDump(p)
	if err != nil || v.Type != "string" || string(v.Str) != "abc" || v.RDBVersion != 11 {
		t.Fatalf("字符串：%+v %v", v, err)
	}
}
