package desktop

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// inprocTransport 把 HTTP 请求直接交给本机内核的处理器（进程内调用，不经网络），响应体经管道流式返回：
// 普通 JSON、文件下载与 SSE 都能用同一套客户端代码处理，本机与远程在调用方没有区别。
type inprocTransport struct {
	handler http.Handler
	// host 请求的 Host（对外服务在运行时用它的地址，接口里按请求推断的链接才有意义）；https 对应对外服务是否用 TLS
	host func() (host string, https bool)
}

func (t *inprocTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	r := req.Clone(req.Context())
	r.RemoteAddr = "local"
	r.RequestURI = r.URL.RequestURI()
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.1", 1, 1
	if r.Body == nil {
		r.Body = http.NoBody
	}
	host, https := "localhost", false
	if t.host != nil {
		host, https = t.host()
	}
	r.Host = host
	if https {
		r.TLS = &tls.ConnectionState{HandshakeComplete: true}
	}
	pr, pw := io.Pipe()
	w := &pipeResponseWriter{header: http.Header{}, pw: pw, ready: make(chan struct{})}
	go func() {
		defer func() {
			if v := recover(); v != nil {
				// 处理器中途放弃（例如下载写到一半出错时 panic(http.ErrAbortHandler)）：让读的一方拿到错误，不当成正常结束
				w.markReady(500)
				if v == http.ErrAbortHandler {
					_ = pw.CloseWithError(errors.New("服务端中断了响应"))
				} else {
					_ = pw.CloseWithError(fmt.Errorf("服务端处理崩溃：%v", v))
				}
				return
			}
			w.markReady(200)
			if err := r.Context().Err(); err != nil {
				// 请求被取消时处理器可能直接返回：别让读的一方当成完整的响应
				_ = pw.CloseWithError(err)
				return
			}
			_ = pw.Close()
		}()
		t.handler.ServeHTTP(w, r)
	}()
	<-w.ready
	resp := &http.Response{
		Status:        fmt.Sprintf("%d %s", w.status, http.StatusText(w.status)),
		StatusCode:    w.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        w.sent,
		Body:          pr,
		ContentLength: -1,
		Request:       req,
	}
	return resp, nil
}

// pipeResponseWriter 是进程内调用的 ResponseWriter：头写定后通知 RoundTrip 返回，正文写进管道。
type pipeResponseWriter struct {
	header http.Header
	sent   http.Header
	pw     *io.PipeWriter
	status int
	once   sync.Once
	ready  chan struct{}
}

func (w *pipeResponseWriter) Header() http.Header { return w.header }

func (w *pipeResponseWriter) markReady(status int) {
	w.once.Do(func() {
		w.status = status
		w.sent = w.header.Clone()
		close(w.ready)
	})
}

func (w *pipeResponseWriter) WriteHeader(status int) {
	if status < 200 && status != http.StatusSwitchingProtocols {
		return // 1xx 信息响应忽略
	}
	w.markReady(status)
}

func (w *pipeResponseWriter) Write(p []byte) (int, error) {
	w.markReady(200)
	return w.pw.Write(p)
}

// Flush SSE 需要（管道写入本来就是直达）。
func (w *pipeResponseWriter) Flush() {}
