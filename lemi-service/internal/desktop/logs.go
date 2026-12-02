package desktop

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/logx"
)

// 核心日志（docs/desktop.md §2.1）：写 <数据目录>/logs/core.log（按大小轮转，保留 3 份）与标准错误；
// 内存里保留最近 2000 行给「关于 → 诊断」（core.logs），诊断面板打开时逐行发 core.log 事件。
// 日志里不出现口令、令牌、Cookie、请求参数。

const ringSize = 2000

// LogLine 是一行日志。
type LogLine struct {
	At    int64  `json:"at"`
	Level string `json:"level"` // debug | info | warn | error
	Text  string `json:"text"`
}

// logRing 保存最近的日志行；follow 打开时把新行交给 sink。
type logRing struct {
	mu     sync.Mutex
	lines  []LogLine
	next   int
	full   bool
	follow atomic.Bool
	ch     chan LogLine
}

func newLogRing() *logRing {
	return &logRing{lines: make([]LogLine, ringSize), ch: make(chan LogLine, 1024)}
}

// Write 接收 slog 文本处理器写出的一条记录（一次 Write 一条）。
func (r *logRing) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\n")
	ln := LogLine{At: time.Now().UnixMilli(), Level: levelOf(text), Text: text}
	r.mu.Lock()
	r.lines[r.next] = ln
	r.next = (r.next + 1) % ringSize
	if r.next == 0 {
		r.full = true
	}
	r.mu.Unlock()
	if r.follow.Load() {
		select {
		case r.ch <- ln:
		default: // 界面读得太慢：丢掉，诊断面板可以再调 core.logs 补
		}
	}
	return len(p), nil
}

// tail 最近 n 行（按时间顺序）。
func (r *logRing) tail(n int) []LogLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []LogLine
	if r.full {
		all = append(all, r.lines[r.next:]...)
	}
	all = append(all, r.lines[:r.next]...)
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	out := make([]LogLine, len(all))
	copy(out, all)
	return out
}

func levelOf(line string) string {
	i := strings.Index(line, "level=")
	if i < 0 {
		return "info"
	}
	v := line[i+6:]
	if j := strings.IndexByte(v, ' '); j >= 0 {
		v = v[:j]
	}
	switch strings.ToUpper(v) {
	case "DEBUG":
		return "debug"
	case "WARN":
		return "warn"
	case "ERROR":
		return "error"
	}
	return "info"
}

// rotatingFile 超过 maxSize 把当前文件改名为 .1（保留 3 份）。
type rotatingFile struct {
	mu      sync.Mutex
	path    string
	f       *os.File
	size    int64
	maxSize int64
}

func openRotating(path string, maxSize int64) (*rotatingFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	r := &rotatingFile{path: path, f: f, maxSize: maxSize}
	if st, err := f.Stat(); err == nil {
		r.size = st.Size()
	}
	return r, nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return len(p), nil
	}
	if r.size+int64(len(p)) > r.maxSize {
		_ = r.f.Close()
		for i := 2; i >= 1; i-- {
			_ = os.Rename(r.path+"."+strconv.Itoa(i), r.path+"."+strconv.Itoa(i+1))
		}
		_ = os.Rename(r.path, r.path+".1")
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			r.f = nil
			return 0, err
		}
		r.f, r.size = f, 0
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// lineWriter 把多个写出目标合成一个；任何一个失败都不影响其他目标（标准错误被关掉时日志文件照写）。
type lineWriter []io.Writer

func (w lineWriter) Write(p []byte) (int, error) {
	for _, x := range w {
		_, _ = x.Write(p)
	}
	return len(p), nil
}

// setupLog 创建核心日志器。
func setupLog(dir, level string, stderr io.Writer) (*slog.Logger, *logRing, io.Closer) {
	ring := newLogRing()
	ws := lineWriter{ring}
	var closer io.Closer = io.NopCloser(nil)
	if f, err := openRotating(filepath.Join(dir, "core.log"), 10<<20); err == nil {
		ws = append(ws, f)
		closer = f
	}
	if stderr != nil {
		ws = append(ws, stderr)
	}
	h := slog.NewTextHandler(ws, &slog.HandlerOptions{Level: logx.ParseLevel(level)})
	return slog.New(h), ring, closer
}
