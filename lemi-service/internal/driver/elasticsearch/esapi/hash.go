package esapi

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/bits"
)

// HashAlgorithm 是备份清单里内容哈希的算法名。
const HashAlgorithm = "lemies-sha256-sum/1"

// DocDigest 一篇文档的摘要：SHA-256(_id ∥ 0 ∥ 路由 ∥ 0 ∥ 规范化的 _source)。source 为 nil（关闭了 _source）时只算 _id 与路由。
func DocDigest(id, routing string, source []byte) ([32]byte, error) {
	h := sha256.New()
	h.Write([]byte(id))
	h.Write([]byte{0})
	h.Write([]byte(routing))
	h.Write([]byte{0})
	if len(source) > 0 {
		c, err := Canonical(source)
		if err != nil {
			return [32]byte{}, err
		}
		h.Write(c)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// SumHash 是与顺序无关的集合哈希：全部单篇摘要按 256 位无符号整数求和（模 2^256）。
// 同一组文档不管按什么顺序读出来结果都相同，等价于「按 _id 排序后整体哈希」，但不需要把全部 _id 放进内存排序。
type SumHash struct {
	limb [4]uint64 // 小端：limb[0] 是最低 64 位
	n    int64
}

// Add 加入一篇文档的摘要。
func (s *SumHash) Add(d [32]byte) {
	var carry uint64
	for i := 0; i < 4; i++ {
		// 摘要按大端解释：最后 8 个字节是最低位
		v := binary.BigEndian.Uint64(d[32-8*(i+1) : 32-8*i])
		s.limb[i], carry = bits.Add64(s.limb[i], v, carry)
	}
	s.n++
}

// Count 加入的文档数。
func (s *SumHash) Count() int64 { return s.n }

// Hex 十六进制（大端，64 个字符）。
func (s *SumHash) Hex() string {
	var b [32]byte
	for i := 0; i < 4; i++ {
		binary.BigEndian.PutUint64(b[32-8*(i+1):32-8*i], s.limb[i])
	}
	return hex.EncodeToString(b[:])
}
