package sqlsplit

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

// pg_dump plain 文件里的 COPY 段：语句之后的数据行原样交给调用方，单独一行 \. 结束，之后继续切分。
func TestReadCopyData(t *testing.T) {
	src := "SET x = 1;\nCOPY public.t (a, b) FROM stdin;\n1\tfoo;bar\n2\t\\N\n3\t\\\\.\n\\.\nSELECT 2;\nCOPY t2 FROM stdin;   \r\n\\.\r\nSELECT 3"
	for _, oneByte := range []bool{false, true} {
		var r io.Reader = strings.NewReader(src)
		if oneByte {
			r = iotest.OneByteReader(r)
		}
		sp := NewSplitter(r, Postgres)
		st, err := sp.Next()
		if err != nil || st.Text != "SET x = 1" {
			t.Fatalf("%q %v", st.Text, err)
		}
		st, _ = sp.Next()
		if st.Text != "COPY public.t (a, b) FROM stdin" || st.StartLine != 2 {
			t.Fatalf("%+v", st)
		}
		var buf bytes.Buffer
		n, err := sp.ReadCopyData(&buf)
		if err != nil || n != 3 {
			t.Fatalf("行数 %d 错误 %v", n, err)
		}
		if buf.String() != "1\tfoo;bar\n2\t\\N\n3\t\\\\.\n" {
			t.Fatalf("数据 %q", buf.String())
		}
		st, _ = sp.Next()
		if st.Text != "SELECT 2" || st.StartLine != 7 {
			t.Fatalf("COPY 之后的语句 %+v", st)
		}
		st, _ = sp.Next()
		if st.Text != "COPY t2 FROM stdin" {
			t.Fatalf("%+v", st)
		}
		buf.Reset()
		if n, err := sp.ReadCopyData(&buf); err != nil || n != 0 || buf.Len() != 0 {
			t.Fatalf("空 COPY：%d %v %q", n, err, buf.String())
		}
		st, _ = sp.Next()
		if st.Text != "SELECT 3" || st.StartLine != 10 {
			t.Fatalf("%+v", st)
		}
		if _, err := sp.Next(); !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	}
}

func TestReadCopyDataTruncated(t *testing.T) {
	sp := NewSplitter(strings.NewReader("COPY t FROM stdin;\n1\n2"), Postgres)
	if _, err := sp.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.ReadCopyData(io.Discard); !errors.Is(err, ErrCopyNotTerminated) {
		t.Fatalf("截断的 COPY 应报错，得到 %v", err)
	}
	sp = NewSplitter(strings.NewReader("COPY t FROM stdin; SELECT 1\n\\.\n"), Postgres)
	if _, err := sp.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.ReadCopyData(io.Discard); err == nil {
		t.Fatal("分号后同一行还有内容应报错")
	}
	// 文件末尾的 \. 没有换行也算结束
	sp = NewSplitter(strings.NewReader("COPY t FROM stdin;\nx\n\\."), Postgres)
	_, _ = sp.Next()
	if n, err := sp.ReadCopyData(io.Discard); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
}

// 大 COPY 段流式读出：内存与数据量无关，超长的单行也能分段写出。
func TestReadCopyDataStreaming(t *testing.T) {
	long := strings.Repeat("x", 3<<20)
	var src strings.Builder
	src.WriteString("COPY t FROM stdin;\n")
	for i := 0; i < 50000; i++ {
		src.WriteString("1\tabc\n")
	}
	src.WriteString(long + "\n\\.\nSELECT 1;")
	sp := NewSplitter(strings.NewReader(src.String()), Postgres)
	if _, err := sp.Next(); err != nil {
		t.Fatal(err)
	}
	cw := &countWriter{}
	n, err := sp.ReadCopyData(cw)
	if err != nil || n != 50001 || cw.n != int64(50000*6+len(long)+1) {
		t.Fatalf("%d %v %d", n, err, cw.n)
	}
	st, err := sp.Next()
	if err != nil || st.Text != "SELECT 1" {
		t.Fatalf("%q %v", st.Text, err)
	}
	if cap(sp.buf) > 8<<20 {
		t.Fatalf("缓冲区涨到 %d 字节", cap(sp.buf))
	}
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func TestPostgresTerminatedAndOffsets(t *testing.T) {
	src := "SELECT $$a;b$$; \\echo hi\nSELECT 2"
	got := Split(src, Postgres)
	want := []string{"SELECT $$a;b$$", "\\echo hi", "SELECT 2"}
	if !reflect.DeepEqual(texts(got), want) {
		t.Fatalf("%q", texts(got))
	}
	checkInvariants(t, src, got)
	if !got[0].Terminated || !got[1].Terminated || got[2].Terminated {
		t.Fatalf("%+v", got)
	}
}

func FuzzSplitPostgres(f *testing.F) {
	for _, c := range loadCases(f) {
		if c.Dialect == Postgres {
			f.Add(c.Input)
		}
	}
	f.Fuzz(func(t *testing.T, src string) {
		got := SplitOptions(src, Postgres, Options{})
		checkInvariants(t, src, got)
		if st := streamAll(t, src, Postgres, Options{}); !reflect.DeepEqual(st, got) {
			t.Fatalf("流式与整段结果不同: %q", src)
		}
	})
}
