package pgbackup

import (
	"bytes"
	"io"
)

// lineFilter 去掉 plain 转储里与 drop 中某一行完全相同的 SQL 行，COPY … FROM stdin 的数据段原样放过（数据里恰好有同样的文本也不动）。
// 最后一行没有换行时在 Close 里写出。
type lineFilter struct {
	w      io.Writer
	drop   map[string]bool
	buf    []byte
	inCopy bool
}

func newLineFilter(w io.Writer, drop map[string]bool) *lineFilter {
	return &lineFilter{w: w, drop: drop}
}

func (f *lineFilter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			f.buf = append(f.buf, p...)
			break
		}
		var line []byte
		if len(f.buf) > 0 {
			f.buf = append(f.buf, p[:i+1]...)
			line = f.buf
		} else {
			line = p[:i+1]
		}
		if err := f.emit(line); err != nil {
			return 0, err
		}
		f.buf = f.buf[:0]
		p = p[i+1:]
	}
	return n, nil
}

func (f *lineFilter) emit(line []byte) error {
	body := bytes.TrimRight(line, "\r\n")
	switch {
	case f.inCopy:
		if string(body) == `\.` {
			f.inCopy = false
		}
	case bytes.HasPrefix(body, []byte("COPY ")) && bytes.HasSuffix(body, []byte(" FROM stdin;")):
		f.inCopy = true
	case f.drop[string(body)]:
		return nil
	}
	_, err := f.w.Write(line)
	return err
}

// Close 写出最后一行（没有换行结尾时）。
func (f *lineFilter) Close() error {
	if len(f.buf) == 0 {
		return nil
	}
	err := f.emit(f.buf)
	f.buf = f.buf[:0]
	return err
}
