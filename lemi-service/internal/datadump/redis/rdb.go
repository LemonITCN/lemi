package redis

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// DUMP 负载解码（docs/drivers/redis.md §13.4）：类型字节 + 对象 + RDB 版本（2 字节小端）+ CRC64（8 字节小端）。
// 支持 RDB 版本 9–12 的全部内置类型；模块类型只取出模块名。用于跨版本还原时按类型重建、命令文本导出与还原校验。

// RDB 对象类型。
const (
	rdbString            = 0
	rdbList              = 1
	rdbSet               = 2
	rdbZSet              = 3
	rdbHash              = 4
	rdbZSet2             = 5
	rdbModulePreGA       = 6
	rdbModule2           = 7
	rdbHashZipmap        = 9
	rdbListZiplist       = 10
	rdbSetIntset         = 11
	rdbZSetZiplist       = 12
	rdbHashZiplist       = 13
	rdbListQuicklist     = 14
	rdbStreamListpacks   = 15
	rdbHashListpack      = 16
	rdbZSetListpack      = 17
	rdbListQuicklist2    = 18
	rdbStreamListpacks2  = 19
	rdbSetListpack       = 20
	rdbStreamListpacks3  = 21
	rdbHashMetadataPreGA = 22
	rdbHashLPExPreGA     = 23
	rdbHashMetadata      = 24
	rdbHashLPEx          = 25
	// rdbStreamListpacks5 是 Redis 8.8 起的流（按真实负载核对）：在 STREAM_LISTPACKS_3 的基础上，每个消费组的消费者之后多一个
	// 被 XNACK 退回的 PEL 列表（个数 + 16 字节 ID），流的最后多 IDMP 的设置与记录（Redis 8.6 的 XADD IDMP）。
	// 26 号（只有 IDMP 的中间版本）没有见过真实负载，不猜它的格式，按不支持处理。
	rdbStreamListpacks5 = 27
)

// Value 是解码后的一个键的值。
type Value struct {
	Type   string // string | list | set | zset | hash | stream | module
	Str    []byte
	List   [][]byte
	Set    [][]byte
	ZSet   []ZMember
	Hash   []HashField
	Stream *Stream
	Module string // 模块类型名（ReJSON-RL 等）
	// RDBVersion 负载尾部的 RDB 版本。
	RDBVersion uint16
	// Encoding 负载里的 RDB 类型编号。
	Encoding int
}

// ZMember 是有序集合的成员。
type ZMember struct {
	Member []byte
	Score  float64
}

// HashField 是哈希的字段；ExpireAt 为字段的过期时刻（毫秒时间戳，0 = 不过期，Redis 7.4+）。
type HashField struct {
	Field, Value []byte
	ExpireAt     int64
}

// StreamID 是消息 ID。
type StreamID struct{ Ms, Seq uint64 }

func (id StreamID) String() string {
	return strconv.FormatUint(id.Ms, 10) + "-" + strconv.FormatUint(id.Seq, 10)
}

func (id StreamID) less(o StreamID) bool { return id.Ms < o.Ms || (id.Ms == o.Ms && id.Seq < o.Seq) }

// StreamEntry 是一条消息（字段保持顺序）。
type StreamEntry struct {
	ID     StreamID
	Fields [][2][]byte
}

// PendingEntry 是消费组里待确认的消息。
type PendingEntry struct {
	ID            StreamID
	DeliveryTime  int64
	DeliveryCount uint64
}

// StreamConsumer 是消费者。
type StreamConsumer struct {
	Name       []byte
	SeenTime   int64
	ActiveTime int64 // RDB 版本 3 的流才有，否则为 -1
	PEL        []StreamID
}

// StreamGroup 是消费组。
type StreamGroup struct {
	Name        []byte
	LastID      StreamID
	EntriesRead int64 // -1 = 未知
	PEL         []PendingEntry
	Consumers   []StreamConsumer
	// Nacked 被 XNACK 退回、暂时不属于任何消费者的 PEL 条目（Redis 8.8+）。
	Nacked []StreamID
}

// Stream 是解码后的流。
type Stream struct {
	Entries      []StreamEntry
	Length       uint64
	LastID       StreamID
	FirstID      StreamID
	MaxDeletedID StreamID
	EntriesAdded uint64
	HasMeta      bool // 有 first_id / max_deleted_id / entries_added（STREAM_LISTPACKS_2 起）
	Groups       []StreamGroup
	// IdmpDuration / IdmpMaxSize 幂等写入的设置（XCFGSET，Redis 8.6+；0 = 负载里没有）。记录的生产者与 iid 不还原。
	IdmpDuration uint64
	IdmpMaxSize  uint64
}

// ErrUnsupportedType 解码不了的类型（例如模块类型的内容）。
var ErrUnsupportedType = errors.New("不支持的 RDB 类型")

type rdbReader struct {
	b   []byte
	pos int
}

func (r *rdbReader) errf(format string, a ...any) error {
	return fmt.Errorf("DUMP 负载格式不对（位置 %d）："+format, append([]any{r.pos}, a...)...)
}

func (r *rdbReader) need(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.b) {
		return nil, r.errf("数据不完整")
	}
	out := r.b[r.pos : r.pos+n]
	r.pos += n
	return out, nil
}

func (r *rdbReader) byte() (byte, error) {
	b, err := r.need(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

// length 读长度编码；encoded=true 表示是特殊编码的字符串（值为编码类型）。
func (r *rdbReader) length() (n uint64, encoded bool, err error) {
	c, err := r.byte()
	if err != nil {
		return 0, false, err
	}
	switch c >> 6 {
	case 0:
		return uint64(c & 0x3f), false, nil
	case 1:
		d, err := r.byte()
		if err != nil {
			return 0, false, err
		}
		return uint64(c&0x3f)<<8 | uint64(d), false, nil
	case 2:
		switch c {
		case 0x80:
			b, err := r.need(4)
			if err != nil {
				return 0, false, err
			}
			return uint64(binary.BigEndian.Uint32(b)), false, nil
		case 0x81:
			b, err := r.need(8)
			if err != nil {
				return 0, false, err
			}
			return binary.BigEndian.Uint64(b), false, nil
		}
		return 0, false, r.errf("未知的长度编码 %#x", c)
	}
	return uint64(c & 0x3f), true, nil
}

func (r *rdbReader) len() (int, error) {
	n, enc, err := r.length()
	if err != nil {
		return 0, err
	}
	if enc || n > uint64(len(r.b))*8+1<<20 {
		return 0, r.errf("长度不对")
	}
	return int(n), nil
}

// str 读一个字符串（原样、整数编码或 LZF 压缩）。
func (r *rdbReader) str() ([]byte, error) {
	n, enc, err := r.length()
	if err != nil {
		return nil, err
	}
	if !enc {
		b, err := r.need(int(n))
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), b...), nil
	}
	switch n {
	case 0:
		b, err := r.need(1)
		if err != nil {
			return nil, err
		}
		return []byte(strconv.FormatInt(int64(int8(b[0])), 10)), nil
	case 1:
		b, err := r.need(2)
		if err != nil {
			return nil, err
		}
		return []byte(strconv.FormatInt(int64(int16(binary.LittleEndian.Uint16(b))), 10)), nil
	case 2:
		b, err := r.need(4)
		if err != nil {
			return nil, err
		}
		return []byte(strconv.FormatInt(int64(int32(binary.LittleEndian.Uint32(b))), 10)), nil
	case 3:
		clen, err := r.len()
		if err != nil {
			return nil, err
		}
		ulen, err := r.len()
		if err != nil {
			return nil, err
		}
		in, err := r.need(clen)
		if err != nil {
			return nil, err
		}
		return lzfDecompress(in, ulen)
	}
	return nil, r.errf("未知的字符串编码 %d", n)
}

// lzfDecompress LZF 解压。
func lzfDecompress(in []byte, ulen int) ([]byte, error) {
	out := make([]byte, 0, ulen)
	for i := 0; i < len(in); {
		ctrl := int(in[i])
		i++
		if ctrl < 32 {
			n := ctrl + 1
			if i+n > len(in) {
				return nil, errors.New("LZF 数据不完整")
			}
			out = append(out, in[i:i+n]...)
			i += n
			continue
		}
		n := ctrl >> 5
		ref := len(out) - ((ctrl & 0x1f) << 8) - 1
		if n == 7 {
			if i >= len(in) {
				return nil, errors.New("LZF 数据不完整")
			}
			n += int(in[i])
			i++
		}
		if i >= len(in) {
			return nil, errors.New("LZF 数据不完整")
		}
		ref -= int(in[i])
		i++
		n += 2
		if ref < 0 {
			return nil, errors.New("LZF 回溯越界")
		}
		for k := 0; k < n; k++ {
			out = append(out, out[ref+k])
		}
	}
	if len(out) != ulen {
		return nil, errors.New("LZF 解压后的长度不对")
	}
	return out, nil
}

// doubleText 旧格式的浮点数（长度字节 + 文本；253/254/255 为 NaN/+inf/-inf）。
func (r *rdbReader) doubleText() (float64, error) {
	n, err := r.byte()
	if err != nil {
		return 0, err
	}
	switch n {
	case 253:
		return math.NaN(), nil
	case 254:
		return math.Inf(1), nil
	case 255:
		return math.Inf(-1), nil
	}
	b, err := r.need(int(n))
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(string(b), 64)
}

func (r *rdbReader) doubleBin() (float64, error) {
	b, err := r.need(8)
	if err != nil {
		return 0, err
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(b)), nil
}

func (r *rdbReader) millis() (int64, error) {
	b, err := r.need(8)
	if err != nil {
		return 0, err
	}
	return int64(binary.LittleEndian.Uint64(b)), nil
}

func (r *rdbReader) lenU64() (uint64, error) {
	n, enc, err := r.length()
	if err != nil {
		return 0, err
	}
	if enc {
		return 0, r.errf("长度不对")
	}
	return n, nil
}

func (r *rdbReader) streamID() (StreamID, error) {
	ms, err := r.lenU64()
	if err != nil {
		return StreamID{}, err
	}
	seq, err := r.lenU64()
	if err != nil {
		return StreamID{}, err
	}
	return StreamID{ms, seq}, nil
}

func rawStreamID(b []byte) StreamID {
	return StreamID{binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:16])}
}

// ---------------- ziplist / listpack / intset ----------------

// ziplistEntries 解出 ziplist 的全部元素（整数写成十进制文本）。
func ziplistEntries(z []byte) ([][]byte, error) {
	if len(z) < 11 {
		return nil, errors.New("ziplist 太短")
	}
	var out [][]byte
	p := 10
	for {
		if p >= len(z) {
			return nil, errors.New("ziplist 不完整（没有结尾）")
		}
		if z[p] == 0xff {
			break
		}
		// prevlen
		if z[p] == 0xfe {
			p += 5
		} else {
			p++
		}
		if p >= len(z) {
			return nil, errors.New("ziplist 不完整")
		}
		enc := z[p]
		switch {
		case enc>>6 == 0:
			n := int(enc & 0x3f)
			p++
			if p+n > len(z) {
				return nil, errors.New("ziplist 不完整")
			}
			out = append(out, append([]byte(nil), z[p:p+n]...))
			p += n
		case enc>>6 == 1:
			if p+2 > len(z) {
				return nil, errors.New("ziplist 不完整")
			}
			n := int(enc&0x3f)<<8 | int(z[p+1])
			p += 2
			if p+n > len(z) {
				return nil, errors.New("ziplist 不完整")
			}
			out = append(out, append([]byte(nil), z[p:p+n]...))
			p += n
		case enc>>6 == 2:
			if p+5 > len(z) {
				return nil, errors.New("ziplist 不完整")
			}
			n := int(binary.BigEndian.Uint32(z[p+1 : p+5]))
			p += 5
			if p+n > len(z) {
				return nil, errors.New("ziplist 不完整")
			}
			out = append(out, append([]byte(nil), z[p:p+n]...))
			p += n
		default:
			var v int64
			var size int
			switch enc {
			case 0xc0:
				size = 2
			case 0xd0:
				size = 4
			case 0xe0:
				size = 8
			case 0xf0:
				size = 3
			case 0xfe:
				size = 1
			default:
				if enc >= 0xf1 && enc <= 0xfd {
					v, size = int64(enc&0x0f)-1, 0
				} else {
					return nil, fmt.Errorf("ziplist 未知编码 %#x", enc)
				}
			}
			p++
			if p+size > len(z) {
				return nil, errors.New("ziplist 不完整")
			}
			b := z[p : p+size]
			switch size {
			case 1:
				v = int64(int8(b[0]))
			case 2:
				v = int64(int16(binary.LittleEndian.Uint16(b)))
			case 3:
				v = int64(int32(uint32(b[0])|uint32(b[1])<<8|uint32(b[2])<<16) << 8 >> 8)
			case 4:
				v = int64(int32(binary.LittleEndian.Uint32(b)))
			case 8:
				v = int64(binary.LittleEndian.Uint64(b))
			}
			p += size
			out = append(out, []byte(strconv.FormatInt(v, 10)))
		}
	}
	return out, nil
}

// listpackEntries 解出 listpack 的全部元素（整数写成十进制文本）。
func listpackEntries(lp []byte) ([][]byte, error) {
	if len(lp) < 7 {
		return nil, errors.New("listpack 太短")
	}
	var out [][]byte
	p := 6
	for {
		if p >= len(lp) {
			return nil, errors.New("listpack 不完整（没有结尾）")
		}
		if lp[p] == 0xff {
			break
		}
		start := p
		enc := lp[p]
		var val []byte
		switch {
		case enc&0x80 == 0: // 7 位无符号整数
			val = []byte(strconv.Itoa(int(enc & 0x7f)))
			p++
		case enc&0xc0 == 0x80: // 6 位长度字符串
			n := int(enc & 0x3f)
			p++
			if p+n > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			val = append([]byte(nil), lp[p:p+n]...)
			p += n
		case enc&0xe0 == 0xc0: // 13 位有符号整数
			if p+2 > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			v := int64(enc&0x1f)<<8 | int64(lp[p+1])
			if v >= 1<<12 {
				v -= 1 << 13
			}
			val = []byte(strconv.FormatInt(v, 10))
			p += 2
		case enc&0xf0 == 0xe0: // 12 位长度字符串
			if p+2 > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			n := int(enc&0x0f)<<8 | int(lp[p+1])
			p += 2
			if p+n > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			val = append([]byte(nil), lp[p:p+n]...)
			p += n
		case enc == 0xf0: // 32 位长度字符串
			if p+5 > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			n := int(binary.LittleEndian.Uint32(lp[p+1 : p+5]))
			p += 5
			if p+n > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			val = append([]byte(nil), lp[p:p+n]...)
			p += n
		case enc >= 0xf1 && enc <= 0xf4:
			size := map[byte]int{0xf1: 2, 0xf2: 3, 0xf3: 4, 0xf4: 8}[enc]
			p++
			if p+size > len(lp) {
				return nil, errors.New("listpack 不完整")
			}
			b := lp[p : p+size]
			var v int64
			switch size {
			case 2:
				v = int64(int16(binary.LittleEndian.Uint16(b)))
			case 3:
				v = int64(int32(uint32(b[0])|uint32(b[1])<<8|uint32(b[2])<<16) << 8 >> 8)
			case 4:
				v = int64(int32(binary.LittleEndian.Uint32(b)))
			case 8:
				v = int64(binary.LittleEndian.Uint64(b))
			}
			val = []byte(strconv.FormatInt(v, 10))
			p += size
		default:
			return nil, fmt.Errorf("listpack 未知编码 %#x", enc)
		}
		// backlen：编码 + 数据的总长度占用的字节数
		l := p - start
		switch {
		case l < 128:
			p++
		case l < 16384:
			p += 2
		case l < 2097152:
			p += 3
		case l < 268435456:
			p += 4
		default:
			p += 5
		}
		out = append(out, val)
	}
	return out, nil
}

// intsetEntries 解出 intset 的全部元素。
func intsetEntries(b []byte) ([][]byte, error) {
	if len(b) < 8 {
		return nil, errors.New("intset 太短")
	}
	enc := int(binary.LittleEndian.Uint32(b[:4]))
	n := int(binary.LittleEndian.Uint32(b[4:8]))
	if enc != 2 && enc != 4 && enc != 8 || 8+n*enc > len(b) {
		return nil, errors.New("intset 格式不对")
	}
	out := make([][]byte, n)
	for i := 0; i < n; i++ {
		c := b[8+i*enc : 8+(i+1)*enc]
		var v int64
		switch enc {
		case 2:
			v = int64(int16(binary.LittleEndian.Uint16(c)))
		case 4:
			v = int64(int32(binary.LittleEndian.Uint32(c)))
		case 8:
			v = int64(binary.LittleEndian.Uint64(c))
		}
		out[i] = []byte(strconv.FormatInt(v, 10))
	}
	return out, nil
}

// ---------------- 模块类型名 ----------------

const moduleCharset = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// moduleName 由 64 位模块 ID 得到 9 个字符的类型名（低 10 位是编码版本）。
func moduleName(id uint64) string {
	name := make([]byte, 9)
	id >>= 10
	for j := 8; j >= 0; j-- {
		name[j] = moduleCharset[id&63]
		id >>= 6
	}
	return string(name)
}

// ---------------- 入口 ----------------

// DumpVersion 负载尾部的 RDB 版本（负载太短时为 0）。
func DumpVersion(payload []byte) uint16 {
	if len(payload) < 10 {
		return 0
	}
	return binary.LittleEndian.Uint16(payload[len(payload)-10:])
}

// DecodeDump 解码一个 DUMP 负载。
func DecodeDump(payload []byte) (*Value, error) {
	if len(payload) < 11 {
		return nil, errors.New("DUMP 负载太短")
	}
	r := &rdbReader{b: payload[:len(payload)-10]}
	t, err := r.byte()
	if err != nil {
		return nil, err
	}
	v := &Value{RDBVersion: DumpVersion(payload), Encoding: int(t)}
	if err := decodeObject(r, int(t), v); err != nil {
		return nil, err
	}
	// 必须正好用完：有剩余说明是不认识的新格式，宁可报错也不按猜测的结构解释
	if v.Type != "module" && r.pos != len(r.b) {
		return nil, fmt.Errorf("%w：类型 %d 的负载有 %d 字节没有解析（可能是更新的服务器格式）", ErrUnsupportedType, t, len(r.b)-r.pos)
	}
	return v, nil
}

func decodeObject(r *rdbReader, t int, v *Value) error {
	switch t {
	case rdbString:
		v.Type = "string"
		s, err := r.str()
		v.Str = s
		return err
	case rdbList:
		v.Type = "list"
		n, err := r.len()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			s, err := r.str()
			if err != nil {
				return err
			}
			v.List = append(v.List, s)
		}
		return nil
	case rdbSet:
		v.Type = "set"
		n, err := r.len()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			s, err := r.str()
			if err != nil {
				return err
			}
			v.Set = append(v.Set, s)
		}
		return nil
	case rdbZSet, rdbZSet2:
		v.Type = "zset"
		n, err := r.len()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			m, err := r.str()
			if err != nil {
				return err
			}
			var s float64
			if t == rdbZSet2 {
				s, err = r.doubleBin()
			} else {
				s, err = r.doubleText()
			}
			if err != nil {
				return err
			}
			v.ZSet = append(v.ZSet, ZMember{m, s})
		}
		return nil
	case rdbHash:
		v.Type = "hash"
		n, err := r.len()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			f, err := r.str()
			if err != nil {
				return err
			}
			val, err := r.str()
			if err != nil {
				return err
			}
			v.Hash = append(v.Hash, HashField{Field: f, Value: val})
		}
		return nil
	case rdbHashMetadata, rdbHashMetadataPreGA:
		v.Type = "hash"
		var minExpire int64
		if t == rdbHashMetadata {
			m, err := r.millis()
			if err != nil {
				return err
			}
			minExpire = m
		}
		n, err := r.len()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			ttl, err := r.lenU64()
			if err != nil {
				return err
			}
			f, err := r.str()
			if err != nil {
				return err
			}
			val, err := r.str()
			if err != nil {
				return err
			}
			hf := HashField{Field: f, Value: val}
			if ttl != 0 {
				if t == rdbHashMetadata {
					hf.ExpireAt = int64(ttl) + minExpire - 1
				} else {
					hf.ExpireAt = int64(ttl)
				}
			}
			v.Hash = append(v.Hash, hf)
		}
		return nil
	case rdbHashLPEx, rdbHashLPExPreGA:
		v.Type = "hash"
		if t == rdbHashLPEx {
			if _, err := r.millis(); err != nil {
				return err
			}
		}
		b, err := r.str()
		if err != nil {
			return err
		}
		items, err := listpackEntries(b)
		if err != nil {
			return err
		}
		if len(items)%3 != 0 {
			return errors.New("带字段过期时间的 hash 格式不对")
		}
		for i := 0; i < len(items); i += 3 {
			exp, _ := strconv.ParseInt(string(items[i+2]), 10, 64)
			v.Hash = append(v.Hash, HashField{Field: items[i], Value: items[i+1], ExpireAt: exp})
		}
		return nil
	case rdbListZiplist, rdbListQuicklist, rdbListQuicklist2:
		v.Type = "list"
		if t == rdbListZiplist {
			b, err := r.str()
			if err != nil {
				return err
			}
			items, err := ziplistEntries(b)
			v.List = items
			return err
		}
		n, err := r.len()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			container := uint64(2)
			if t == rdbListQuicklist2 {
				if container, err = r.lenU64(); err != nil {
					return err
				}
			}
			b, err := r.str()
			if err != nil {
				return err
			}
			switch {
			case t == rdbListQuicklist:
				items, err := ziplistEntries(b)
				if err != nil {
					return err
				}
				v.List = append(v.List, items...)
			case container == 1: // PLAIN：一个大元素
				v.List = append(v.List, b)
			default:
				items, err := listpackEntries(b)
				if err != nil {
					return err
				}
				v.List = append(v.List, items...)
			}
		}
		return nil
	case rdbSetIntset, rdbSetListpack:
		v.Type = "set"
		b, err := r.str()
		if err != nil {
			return err
		}
		if t == rdbSetIntset {
			v.Set, err = intsetEntries(b)
		} else {
			v.Set, err = listpackEntries(b)
		}
		return err
	case rdbZSetZiplist, rdbZSetListpack, rdbHashZiplist, rdbHashListpack:
		b, err := r.str()
		if err != nil {
			return err
		}
		var items [][]byte
		if t == rdbZSetZiplist || t == rdbHashZiplist {
			items, err = ziplistEntries(b)
		} else {
			items, err = listpackEntries(b)
		}
		if err != nil {
			return err
		}
		if len(items)%2 != 0 {
			return errors.New("成对的元素个数不对")
		}
		if t == rdbHashZiplist || t == rdbHashListpack {
			v.Type = "hash"
			for i := 0; i < len(items); i += 2 {
				v.Hash = append(v.Hash, HashField{Field: items[i], Value: items[i+1]})
			}
			return nil
		}
		v.Type = "zset"
		for i := 0; i < len(items); i += 2 {
			s, err := strconv.ParseFloat(string(items[i+1]), 64)
			if err != nil {
				return errors.New("有序集合的分数不对")
			}
			v.ZSet = append(v.ZSet, ZMember{items[i], s})
		}
		return nil
	case rdbStreamListpacks, rdbStreamListpacks2, rdbStreamListpacks3, rdbStreamListpacks5:
		v.Type = "stream"
		s, err := decodeStream(r, t)
		v.Stream = s
		return err
	case rdbModule2, rdbModulePreGA:
		v.Type = "module"
		id, err := r.lenU64()
		if err != nil {
			return err
		}
		v.Module = moduleName(id)
		return nil
	case rdbHashZipmap:
		return fmt.Errorf("%w：zipmap（Redis 2.6 以前的格式）", ErrUnsupportedType)
	}
	return fmt.Errorf("%w：%d", ErrUnsupportedType, t)
}

// decodeStream 解码流：listpack 节点里的消息、长度与 ID 元数据、消费组、PEL 与消费者。
func decodeStream(r *rdbReader, t int) (*Stream, error) {
	s := &Stream{}
	nodes, err := r.len()
	if err != nil {
		return nil, err
	}
	for i := 0; i < nodes; i++ {
		key, err := r.str()
		if err != nil {
			return nil, err
		}
		if len(key) != 16 {
			return nil, errors.New("流节点的主 ID 不对")
		}
		master := rawStreamID(key)
		lp, err := r.str()
		if err != nil {
			return nil, err
		}
		items, err := listpackEntries(lp)
		if err != nil {
			return nil, err
		}
		entries, err := streamNode(master, items)
		if err != nil {
			return nil, err
		}
		s.Entries = append(s.Entries, entries...)
	}
	if s.Length, err = r.lenU64(); err != nil {
		return nil, err
	}
	if s.LastID, err = r.streamID(); err != nil {
		return nil, err
	}
	if t >= rdbStreamListpacks2 {
		s.HasMeta = true
		if s.FirstID, err = r.streamID(); err != nil {
			return nil, err
		}
		if s.MaxDeletedID, err = r.streamID(); err != nil {
			return nil, err
		}
		if s.EntriesAdded, err = r.lenU64(); err != nil {
			return nil, err
		}
	}
	ng, err := r.len()
	if err != nil {
		return nil, err
	}
	for i := 0; i < ng; i++ {
		g := StreamGroup{EntriesRead: -1}
		if g.Name, err = r.str(); err != nil {
			return nil, err
		}
		if g.LastID, err = r.streamID(); err != nil {
			return nil, err
		}
		if t >= rdbStreamListpacks2 {
			er, err := r.lenU64()
			if err != nil {
				return nil, err
			}
			g.EntriesRead = int64(er)
		}
		np, err := r.len()
		if err != nil {
			return nil, err
		}
		for j := 0; j < np; j++ {
			raw, err := r.need(16)
			if err != nil {
				return nil, err
			}
			dt, err := r.millis()
			if err != nil {
				return nil, err
			}
			dc, err := r.lenU64()
			if err != nil {
				return nil, err
			}
			g.PEL = append(g.PEL, PendingEntry{ID: rawStreamID(raw), DeliveryTime: dt, DeliveryCount: dc})
		}
		nc, err := r.len()
		if err != nil {
			return nil, err
		}
		for j := 0; j < nc; j++ {
			c := StreamConsumer{ActiveTime: -1}
			if c.Name, err = r.str(); err != nil {
				return nil, err
			}
			if c.SeenTime, err = r.millis(); err != nil {
				return nil, err
			}
			if t >= rdbStreamListpacks3 {
				if c.ActiveTime, err = r.millis(); err != nil {
					return nil, err
				}
			}
			cp, err := r.len()
			if err != nil {
				return nil, err
			}
			for k := 0; k < cp; k++ {
				raw, err := r.need(16)
				if err != nil {
					return nil, err
				}
				c.PEL = append(c.PEL, rawStreamID(raw))
			}
			g.Consumers = append(g.Consumers, c)
		}
		if t == rdbStreamListpacks5 {
			nn, err := r.len()
			if err != nil {
				return nil, err
			}
			for k := 0; k < nn; k++ {
				raw, err := r.need(16)
				if err != nil {
					return nil, err
				}
				g.Nacked = append(g.Nacked, rawStreamID(raw))
			}
		}
		s.Groups = append(s.Groups, g)
	}
	if t == rdbStreamListpacks5 {
		// IDMP：时长、上限、记录的生产者（名字 + iid 列表，每个 iid 带消息 ID）、累计写入数、重复数
		if s.IdmpDuration, err = r.lenU64(); err != nil {
			return nil, err
		}
		if s.IdmpMaxSize, err = r.lenU64(); err != nil {
			return nil, err
		}
		np, err := r.len()
		if err != nil {
			return nil, err
		}
		for i := 0; i < np; i++ {
			if _, err := r.str(); err != nil {
				return nil, err
			}
			ni, err := r.len()
			if err != nil {
				return nil, err
			}
			for j := 0; j < ni; j++ {
				if _, err := r.str(); err != nil {
					return nil, err
				}
				if _, err := r.streamID(); err != nil {
					return nil, err
				}
			}
		}
		for i := 0; i < 2; i++ {
			if _, err := r.lenU64(); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

func atoi(b []byte) (int64, error) { return strconv.ParseInt(string(b), 10, 64) }

// streamNode 解出一个 listpack 节点里的消息（跳过删除标记）。
// 主条目：count、deleted、主字段数、主字段…、0；之后每条：flags、ms 差、seq 差、[同主字段时只有值 | 字段数 + 字段值对]、lp-count。
func streamNode(master StreamID, items [][]byte) ([]StreamEntry, error) {
	bad := errors.New("流节点格式不对")
	p := 0
	next := func() ([]byte, error) {
		if p >= len(items) {
			return nil, bad
		}
		v := items[p]
		p++
		return v, nil
	}
	nextInt := func() (int64, error) {
		b, err := next()
		if err != nil {
			return 0, err
		}
		return atoi(b)
	}
	count, err := nextInt()
	if err != nil {
		return nil, err
	}
	deleted, err := nextInt()
	if err != nil {
		return nil, err
	}
	nmf, err := nextInt()
	if err != nil {
		return nil, err
	}
	masterFields := make([][]byte, nmf)
	for i := range masterFields {
		if masterFields[i], err = next(); err != nil {
			return nil, err
		}
	}
	if _, err := next(); err != nil { // 主条目结尾的 0
		return nil, err
	}
	var out []StreamEntry
	for total := count + deleted; total > 0; total-- {
		flags, err := nextInt()
		if err != nil {
			return nil, err
		}
		dms, err := nextInt()
		if err != nil {
			return nil, err
		}
		dseq, err := nextInt()
		if err != nil {
			return nil, err
		}
		e := StreamEntry{ID: StreamID{master.Ms + uint64(dms), master.Seq + uint64(dseq)}}
		if flags&2 != 0 { // SAMEFIELDS
			for _, f := range masterFields {
				val, err := next()
				if err != nil {
					return nil, err
				}
				e.Fields = append(e.Fields, [2][]byte{f, val})
			}
		} else {
			nf, err := nextInt()
			if err != nil {
				return nil, err
			}
			for i := int64(0); i < nf; i++ {
				f, err := next()
				if err != nil {
					return nil, err
				}
				val, err := next()
				if err != nil {
					return nil, err
				}
				e.Fields = append(e.Fields, [2][]byte{f, val})
			}
		}
		if _, err := next(); err != nil { // lp-count
			return nil, err
		}
		if flags&1 == 0 { // 没有删除标记
			out = append(out, e)
		}
	}
	return out, nil
}
