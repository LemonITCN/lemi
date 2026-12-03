// Package mongodb 是 MongoDB 的自研导出导入（docs/drivers/mongodb.md §11）：.lemimongo 包（tar：每集合 NDJSON，
// Extended JSON v2 canonical，逐值往返一致；集合选项与索引清单）、mongoexport JSON 导入、mongodump 归档解析，
// 以及还原校验用的内容哈希。只依赖官方 Go 驱动，不依赖 Lemi 的其他包。
package mongodb

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/bits"
)

// HashAlgorithm 是内容哈希的算法名（写进备份清单）。
const HashAlgorithm = "sha256-bson-sum"

// Hasher 是与文档顺序无关的内容哈希：每篇文档原始 BSON 字节的 SHA-256 视为 256 位无符号整数（大端），全部相加取模 2^256。
// 同一个集合里 _id 唯一，相加不会像异或那样两两抵消；mongodump 归档里文档是自然顺序，也能直接算。
type Hasher struct {
	limbs [4]uint64 // 小端：limbs[0] 是最低 64 位
	n     int64
}

// NewHasher 新的哈希。
func NewHasher() *Hasher { return &Hasher{} }

// Add 加入一篇文档（原始 BSON 字节）。
func (h *Hasher) Add(doc []byte) {
	d := sha256.Sum256(doc)
	var carry uint64
	for i := 0; i < 4; i++ {
		v := binary.BigEndian.Uint64(d[(3-i)*8 : (4-i)*8])
		h.limbs[i], carry = bits.Add64(h.limbs[i], v, carry)
	}
	h.n++
}

// Count 已加入的文档数。
func (h *Hasher) Count() int64 { return h.n }

// Sum 十六进制哈希（64 位十六进制）。
func (h *Hasher) Sum() string {
	out := make([]byte, 32)
	for i := 0; i < 4; i++ {
		binary.BigEndian.PutUint64(out[(3-i)*8:(4-i)*8], h.limbs[i])
	}
	return hex.EncodeToString(out)
}
