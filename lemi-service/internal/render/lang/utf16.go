package lang

import "unicode/utf8"

// u16 把字节偏移换算成 UTF-16 偏移。按递增顺序查询时是线性的（游标只向前走）。
type u16 struct {
	s    string
	b, u int
}

func newU16(s string) *u16 { return &u16{s: s} }

func (c *u16) at(b int) int {
	if b < c.b {
		c.b, c.u = 0, 0
	}
	if b > len(c.s) {
		b = len(c.s)
	}
	for c.b < b {
		r, size := utf8.DecodeRuneInString(c.s[c.b:])
		if r >= 0x10000 {
			c.u += 2
		} else {
			c.u++
		}
		c.b += size
	}
	return c.u
}

// u16ToByte 把 UTF-16 偏移换算成字节偏移；落在代理对中间时取该字符开头；越界时截到两端。
func u16ToByte(s string, u int) int {
	if u <= 0 {
		return 0
	}
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if n+w > u {
			return i
		}
		n += w
		i += size
		if n == u {
			return i
		}
	}
	return len(s)
}

// u16Len 返回字符串的 UTF-16 长度。
func u16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
