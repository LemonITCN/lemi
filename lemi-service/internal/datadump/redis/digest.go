package redis

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash"
	"math"
	"math/bits"
	"sort"
	"strconv"
)

// 内容哈希（docs/drivers/redis.md §13.5）：每个键的逻辑摘要与编码、RDB 版本、无关顺序的部分无关；
// 库的哈希是全部键的 SHA-256(键名 ‖ 逻辑摘要) 按 256 位无符号整数求和，与扫描顺序无关。

// HashAlgorithm 写进备份清单的哈希算法名。
const HashAlgorithm = "lemi-redis-sum256/1"

func writeBytes(h hash.Hash, b []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	h.Write(n[:])
	h.Write(b)
}

func writeUint(h hash.Hash, v uint64) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], v)
	h.Write(n[:])
}

// scoreText 分数的规范文本：最短往返表示，无穷大写 +inf / -inf。
func scoreText(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// ValueDigest 一个值的逻辑摘要。module 类型用 raw（JSON 文本或去掉尾部的 DUMP 负载）。
func ValueDigest(v *Value, raw []byte, hasTTL bool) [32]byte {
	h := sha256.New()
	writeBytes(h, []byte(v.Type))
	switch v.Type {
	case "string":
		writeBytes(h, v.Str)
	case "list":
		writeUint(h, uint64(len(v.List)))
		for _, e := range v.List {
			writeBytes(h, e)
		}
	case "set":
		list := append([][]byte(nil), v.Set...)
		sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i], list[j]) < 0 })
		writeUint(h, uint64(len(list)))
		for _, e := range list {
			writeBytes(h, e)
		}
	case "hash":
		list := append([]HashField(nil), v.Hash...)
		sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i].Field, list[j].Field) < 0 })
		writeUint(h, uint64(len(list)))
		for _, f := range list {
			writeBytes(h, f.Field)
			writeBytes(h, f.Value)
		}
	case "zset":
		list := append([]ZMember(nil), v.ZSet...)
		sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i].Member, list[j].Member) < 0 })
		writeUint(h, uint64(len(list)))
		for _, m := range list {
			writeBytes(h, m.Member)
			writeBytes(h, []byte(scoreText(m.Score)))
		}
	case "stream":
		s := v.Stream
		writeUint(h, uint64(len(s.Entries)))
		for _, e := range s.Entries {
			writeBytes(h, []byte(e.ID.String()))
			writeUint(h, uint64(len(e.Fields)))
			for _, f := range e.Fields {
				writeBytes(h, f[0])
				writeBytes(h, f[1])
			}
		}
		if s.LastID != (StreamID{}) {
			writeBytes(h, []byte(s.LastID.String()))
		}
		groups := append([]StreamGroup(nil), s.Groups...)
		sort.Slice(groups, func(i, j int) bool { return bytes.Compare(groups[i].Name, groups[j].Name) < 0 })
		writeUint(h, uint64(len(groups)))
		for _, g := range groups {
			writeBytes(h, g.Name)
			writeBytes(h, []byte(g.LastID.String()))
		}
	default:
		writeBytes(h, raw)
	}
	if hasTTL {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// payloadBody 去掉 DUMP 负载的 10 字节尾部（RDB 版本 + CRC64）。
func payloadBody(p []byte) []byte {
	if len(p) < 10 {
		return p
	}
	return p[:len(p)-10]
}

// canonicalJSON 规范化 JSON 文本（对象的键排序、数字保持原文），用作 ReJSON 的摘要。
func canonicalJSON(text string) []byte {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []byte(text)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(text)
	}
	return b
}

// KeyDigest 一个键的逻辑摘要：能解码的按值，ReJSON 按规范化的 JSON 文本，其他模块类型与解码失败的按去掉尾部的负载。
func KeyDigest(payload []byte, jsonText string, hasTTL bool) [32]byte {
	v, err := DecodeDump(payload)
	if err != nil {
		v = &Value{Type: "raw"}
	}
	raw := payloadBody(payload)
	if v.Type == "module" && jsonText != "" {
		raw = canonicalJSON(jsonText)
	}
	if v.Type == "module" || v.Type == "raw" {
		v = &Value{Type: "module"}
	}
	return ValueDigest(v, raw, hasTTL)
}

// SumHash 是与顺序无关的库哈希：Σ SHA-256(键名 ‖ 逻辑摘要) mod 2^256。
type SumHash struct {
	limbs [4]uint64 // 大端：limbs[0] 最高
	n     int64
}

// Add 加入一个键。
func (s *SumHash) Add(key []byte, digest [32]byte) {
	h := sha256.New()
	writeBytes(h, key)
	h.Write(digest[:])
	sum := h.Sum(nil)
	var carry uint64
	for i := 3; i >= 0; i-- {
		s.limbs[i], carry = bits.Add64(s.limbs[i], binary.BigEndian.Uint64(sum[i*8:i*8+8]), carry)
	}
	s.n++
}

// Count 加入的键数。
func (s *SumHash) Count() int64 { return s.n }

// Hex 十六进制（64 位字符）。
func (s *SumHash) Hex() string {
	var b [32]byte
	for i, l := range s.limbs {
		binary.BigEndian.PutUint64(b[i*8:], l)
	}
	return hex.EncodeToString(b[:])
}
