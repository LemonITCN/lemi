package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 文件操作（docs/desktop.md §7）：文件一律由核心在本机磁盘上读写，界面只给路径（系统打开/保存对话框选的绝对路径）。
// 带 op（界面生成的字符串）的操作进行中发 file.progress {op, done, total}（total 未知为 -1），最多每 100 毫秒一次，结束时再发一次；
// 用 cancel 按请求 id 取消。写文件先写同目录临时文件再改名，失败或取消都不留半截文件。

const maxTextFile = 64 << 20

// progress 进度事件节流。
type progress struct {
	c     *Core
	op    string
	total int64
	mu    sync.Mutex
	done  int64
	last  time.Time
}

func (c *Core) newProgress(op string, total int64) *progress {
	return &progress{c: c, op: op, total: total}
}

func (p *progress) add(n int) {
	if p == nil || p.op == "" {
		return
	}
	p.mu.Lock()
	p.done += int64(n)
	emit := time.Since(p.last) >= 100*time.Millisecond
	if emit {
		p.last = time.Now()
	}
	done, total := p.done, p.total
	p.mu.Unlock()
	if emit {
		p.c.emit("file.progress", map[string]any{"op": p.op, "done": done, "total": total})
	}
}

func (p *progress) finish() {
	if p == nil || p.op == "" {
		return
	}
	p.mu.Lock()
	done, total := p.done, p.total
	p.mu.Unlock()
	p.c.emit("file.progress", map[string]any{"op": p.op, "done": done, "total": total, "finished": true})
}

type countingReader struct {
	r io.Reader
	p *progress
}

func (cr *countingReader) Read(b []byte) (int, error) {
	n, err := cr.r.Read(b)
	if n > 0 {
		cr.p.add(n)
	}
	return n, err
}

// absPath 只接受绝对路径（界面从系统对话框拿到的）。
func absPath(p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", badRequest("文件路径必须是绝对路径")
	}
	return filepath.Clean(p), nil
}

// saveStream 把 r 写到 dest：同目录临时文件 → fsync → 改名。已有文件保留原来的权限，新文件 0644。
func saveStream(ctx context.Context, dest string, r io.Reader) (int64, error) {
	dir := filepath.Dir(dest)
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return 0, Errf(CodeIOError, "目录不存在：%s", dir)
	}
	perm := os.FileMode(0o644)
	if fi, err := os.Stat(dest); err == nil {
		if fi.IsDir() {
			return 0, Errf(CodeIOError, "%s 是目录", dest)
		}
		perm = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".lemi-*")
	if err != nil {
		return 0, Errf(CodeIOError, "无法写入 %s：%v", dir, err)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	n, err := io.Copy(f, r)
	if err != nil {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		return n, err
	}
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	if err := f.Sync(); err != nil {
		return n, Errf(CodeIOError, "写入失败：%v", err)
	}
	if err := f.Close(); err != nil {
		return n, Errf(CodeIOError, "写入失败：%v", err)
	}
	_ = os.Chmod(tmp, perm)
	if err := os.Rename(tmp, dest); err != nil {
		return n, Errf(CodeIOError, "保存失败：%v", err)
	}
	ok = true
	return n, nil
}

// downloadTo 发 GET/POST 请求，把响应体流式写到 dest。
func (c *Core) downloadTo(ctx context.Context, ep *endpoint, req *http.Request, dest, op string) (map[string]any, error) {
	resp, err := c.send(ep, req, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	total := resp.ContentLength
	if total <= 0 {
		// 进程内的响应没有经过 HTTP 解析，长度只在头里
		if n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && n > 0 {
			total = n
		} else {
			total = -1
		}
	}
	pg := c.newProgress(op, total)
	n, err := saveStream(ctx, dest, &countingReader{r: resp.Body, p: pg})
	if err != nil {
		var re *Error
		if errors.As(err, &re) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, c.netError(ep, ctx, err)
	}
	if total > 0 && n != total {
		_ = os.Remove(dest)
		return nil, Errf(CodeServerOffline, "下载不完整（%d / %d 字节）", n, total)
	}
	pg.finish()
	out := map[string]any{"path": dest, "size": n}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		out["filename"] = params["filename"]
	}
	return out, nil
}

// file.download {server, url, dest, op?} → {path, size, filename?}：下载服务端给出的一次性链接（/api/v1/downloads/<令牌>）。
func (c *Core) mFileDownload(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string `json:"server"`
		URL    string `json:"url"`
		Dest   string `json:"dest"`
		Op     string `json:"op"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	dest, err := absPath(in.Dest)
	if err != nil {
		return nil, err
	}
	ep, err := c.endpoint(ctx, in.Server)
	if err != nil {
		return nil, err
	}
	path := in.URL
	if u, err := url.Parse(in.URL); err == nil && u.IsAbs() {
		// 绝对地址只接受这台服务器自己的
		if ep.remote == nil || u.Scheme+"://"+u.Host != ep.remote.origin {
			return nil, badRequest("只能下载这台服务器上的链接")
		}
		path = u.RequestURI()
	}
	req, err := c.newRequest(ctx, ep, http.MethodGet, path, nil, nil, "", map[string]string{"Accept": "*/*"})
	if err != nil {
		return nil, err
	}
	return c.downloadTo(ctx, ep, req, dest, in.Op)
}

// file.api_to_file {server, method, path, query?, body?, dest, op?} → {path, size, filename}：调用返回文件流的接口并写到 dest。
func (c *Core) mFileAPIToFile(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string          `json:"server"`
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Query  map[string]any  `json:"query"`
		Body   json.RawMessage `json:"body"`
		Dest   string          `json:"dest"`
		Op     string          `json:"op"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	dest, err := absPath(in.Dest)
	if err != nil {
		return nil, err
	}
	method := strings.ToUpper(in.Method)
	if method == "" {
		method = http.MethodGet
	}
	if !allowedMethods[method] {
		return nil, badRequest("不支持的请求方法 %s", in.Method)
	}
	q, err := queryValues(in.Query)
	if err != nil {
		return nil, err
	}
	ep, err := c.endpoint(ctx, in.Server)
	if err != nil {
		return nil, err
	}
	var body io.Reader
	ct := ""
	if b := bytes.TrimSpace(in.Body); method != http.MethodGet && len(b) > 0 && string(b) != "null" {
		body, ct = bytes.NewReader(b), "application/json"
	} else if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
		body, ct = strings.NewReader("{}"), "application/json"
	}
	req, err := c.newRequest(ctx, ep, method, in.Path, q, body, ct, map[string]string{"Accept": "*/*"})
	if err != nil {
		return nil, err
	}
	out, err := c.downloadTo(ctx, ep, req, dest, in.Op)
	if err != nil {
		return nil, err
	}
	if _, ok := out["filename"]; !ok {
		out["filename"] = ""
	}
	return out, nil
}

// file.upload {server, path, file, field?, form?, method?, op?} → 接口返回的 JSON（即 r 就是响应体）：
// 以 multipart 流式上传本机文件（SQLite 上传、导入、运行 SQL 文件、CA 证书等）。
func (c *Core) mFileUpload(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string         `json:"server"`
		Path   string         `json:"path"`
		File   string         `json:"file"`
		Field  string         `json:"field"`
		Form   map[string]any `json:"form"`
		Method string         `json:"method"`
		Op     string         `json:"op"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	file, err := absPath(in.File)
	if err != nil {
		return nil, err
	}
	method := strings.ToUpper(in.Method)
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodPost && method != http.MethodPut {
		return nil, badRequest("上传只支持 POST 与 PUT")
	}
	field := in.Field
	if field == "" {
		field = "file"
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, Errf(CodeIOError, "打开文件失败：%v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return nil, Errf(CodeIOError, "不是普通文件：%s", file)
	}
	ep, err := c.endpoint(ctx, in.Server)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	pg := c.newProgress(in.Op, st.Size())
	go func() {
		err := func() error {
			for k, v := range in.Form {
				var s string
				switch x := v.(type) {
				case string:
					s = x
				case nil:
					continue
				default:
					b, _ := json.Marshal(x)
					s = string(b)
				}
				if err := mw.WriteField(k, s); err != nil {
					return err
				}
			}
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(field), escapeQuotes(filepath.Base(file))))
			h.Set("Content-Type", "application/octet-stream")
			part, err := mw.CreatePart(h)
			if err != nil {
				return err
			}
			if _, err := io.Copy(part, &countingReader{r: f, p: pg}); err != nil {
				return err
			}
			return mw.Close()
		}()
		_ = pw.CloseWithError(err)
	}()
	req, err := c.newRequest(ctx, ep, method, in.Path, nil, pr, mw.FormDataContentType(), nil)
	if err != nil {
		_ = pr.CloseWithError(err)
		return nil, err
	}
	req.Header.Set("X-Lemi-Upload", "1")
	resp, err := c.send(ep, req, false)
	_ = pr.Close()
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody))
	if err != nil {
		return nil, c.netError(ep, ctx, err)
	}
	pg.finish()
	return bodyValue(resp.Header, data), nil
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "")

func escapeQuotes(s string) string { return quoteEscaper.Replace(s) }

// file.read_text {path} → {text, size, bom}：读 .sql 脚本（UTF-8，去掉 BOM；上限 64 MB）。
func (c *Core) mFileReadText(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	path, err := absPath(in.Path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, Errf(CodeIOError, "打开文件失败：%v", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTextFile+1))
	if err != nil {
		return nil, Errf(CodeIOError, "读取失败：%v", err)
	}
	if len(b) > maxTextFile {
		return nil, Errf(CodeIOError, "文件超过 %d MB，请用「运行 SQL 文件」", maxTextFile>>20)
	}
	bom := bytes.HasPrefix(b, []byte("\xef\xbb\xbf"))
	if bom {
		b = b[3:]
	}
	return map[string]any{"text": string(b), "size": len(b), "bom": bom, "valid_utf8": utf8.Valid(b)}, nil
}

// file.write_text {path, text, bom?} → {path, size}：保存 .sql 脚本（临时文件 + 改名）。
func (c *Core) mFileWriteText(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Path string `json:"path"`
		Text string `json:"text"`
		BOM  bool   `json:"bom"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	path, err := absPath(in.Path)
	if err != nil {
		return nil, err
	}
	data := []byte(in.Text)
	if in.BOM {
		data = append([]byte("\xef\xbb\xbf"), data...)
	}
	n, err := saveStream(ctx, path, bytes.NewReader(data))
	if err != nil {
		return nil, toRPCError(err)
	}
	return map[string]any{"path": path, "size": n}, nil
}
