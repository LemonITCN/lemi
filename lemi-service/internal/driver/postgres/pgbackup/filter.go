package pgbackup

import (
	"bufio"
	"bytes"
	"io"
	"regexp"
	"strings"
)

// lineFilter 按行改写 plain 转储里的 SQL 行（COPY … FROM stdin 的数据段原样放过，数据里恰好有同样的文本也不动）：
// 与 drop 里某一行完全相同的行去掉，rewrite 不为空时可以把一行换成别的文本。最后一行没有换行时在 Close 里写出。
type lineFilter struct {
	w       io.Writer
	drop    map[string]bool
	rewrite func(line string) (string, bool)
	buf     []byte
	inCopy  bool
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
	case f.rewrite != nil:
		if s, ok := f.rewrite(string(body)); ok {
			_, err := io.WriteString(f.w, s+"\n")
			return err
		}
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

// reDropConstraint pg_dump --clean 写的删约束语句。
var reDropConstraint = regexp.MustCompile(`^ALTER TABLE IF EXISTS ONLY ((?:"(?:[^"]|"")*"|[^\s".]+)\.(?:"(?:[^"]|"")*"|[^\s".]+)) DROP CONSTRAINT IF EXISTS ("(?:[^"]|"")*"|[^\s";]+);$`)

// guardInheritedDrop 把 pg_dump --clean 的「ALTER TABLE IF EXISTS ONLY 表 DROP CONSTRAINT IF EXISTS 约束;」改成只在约束不是继承来的时候
// 才删：分区子表的主键、唯一约束挂在父表的约束上，单独删会报「cannot drop inherited constraint」（覆盖还原含分区表的备份时
// 整个还原失败）；父表的约束删掉时子表的会一起删掉，所以跳过它们结果相同。
func guardInheritedDrop(line string) (string, bool) {
	m := reDropConstraint.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	name := m[2]
	if strings.HasPrefix(name, `"`) {
		name = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	}
	lit := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	return "DO $lemi_clean$ BEGIN IF EXISTS (SELECT 1 FROM pg_catalog.pg_constraint WHERE conrelid = pg_catalog.to_regclass(" + lit(m[1]) +
		") AND conname = " + lit(name) + " AND conparentid = 0 AND (coninhcount = 0 OR conislocal)) THEN " + line + " END IF; END $lemi_clean$;", true
}

// restoreInput psql 还原 pg_dump 备份时的输入：删约束的语句加上「不是继承来的才删」的保护。
func restoreInput(src io.Reader) io.Reader {
	r := &filterReader{src: bufio.NewReaderSize(src, 256<<10)}
	r.f = &lineFilter{w: &r.out, rewrite: guardInheritedDrop}
	return r
}

// filterReader 边读边按行改写（不开协程，读多少改多少）。
type filterReader struct {
	src *bufio.Reader
	f   *lineFilter
	out bytes.Buffer
	err error
}

func (r *filterReader) Read(p []byte) (int, error) {
	for r.out.Len() == 0 && r.err == nil {
		line, err := r.src.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := r.f.Write(line); werr != nil {
				r.err = werr
				break
			}
		}
		if err == io.EOF {
			r.err = io.EOF
			if cerr := r.f.Close(); cerr != nil {
				r.err = cerr
			}
		} else if err != nil {
			r.err = err
		}
	}
	if r.out.Len() > 0 {
		return r.out.Read(p)
	}
	return 0, r.err
}
