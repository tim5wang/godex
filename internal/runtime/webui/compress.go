// godex-feature: webui
// 静态资源响应压缩：对 js/css/html/svg/json 等文本资源按请求做 gzip，
// 已压缩格式（woff/woff2/ttf/png/jpg/gz/br 等）保持原样；压缩结果进有界 LRU，
// 同一构建下重复请求直接复用字节。可压缩资源一律带 Vary: Accept-Encoding。
package webui

import (
	"bytes"
	"compress/gzip"
	"container/list"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	// gzipCacheMaxBytes 限制压缩产物常驻内存的上限。真实 dist 的文本资源
	// 压缩后合计约 2.2MB，32MB 足够放下多份磁盘 dist（开发模式切换构建）。
	gzipCacheMaxBytes = 32 << 20
	// varyAcceptEncoding 是任何随 Accept-Encoding 变化的响应必须带的 Vary 维度。
	varyAcceptEncoding = "Accept-Encoding"
)

// compressibleExt 列出值得 gzip 的文本类扩展名。
// 字体（woff/woff2/ttf/otf/eot）、图片（png/jpg/jpeg/gif/webp/avif/ico）
// 与已压缩容器（gz/br/zip）刻意不在其中：它们本身已是压缩格式，
// 再压一遍只烧 CPU，产物反而可能更大。
var compressibleExt = map[string]struct{}{
	".js":   {},
	".mjs":  {},
	".cjs":  {},
	".css":  {},
	".html": {},
	".htm":  {},
	".svg":  {},
	".json": {},
	".map":  {},
	".txt":  {},
	".xml":  {},
	".wasm": {},
}

// contentTypeByExt 为压缩路径显式给出 Content-Type。
// 不能依赖 http.ServeContent 嗅探：它嗅探的是 gzip 后的字节，会得出
// application/octet-stream。mime.TypeByExtension 优先，缺失时回落到这张表。
var contentTypeByExt = map[string]string{
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".cjs":  "text/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".html": "text/html; charset=utf-8",
	".htm":  "text/html; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json",
	".map":  "application/json",
	".txt":  "text/plain; charset=utf-8",
	".xml":  "text/xml; charset=utf-8",
	".wasm": "application/wasm",
}

// isCompressibleName 判断 fileName 的扩展名是否值得 gzip。
// 用扩展名而不是嗅探出的 Content-Type 决策：dist 的文件名就是权威来源，
// 且避免为做判断去读整个文件。
func isCompressibleName(fileName string) bool {
	_, ok := compressibleExt[strings.ToLower(extOf(fileName))]
	return ok
}

// extOf 返回最后一个 '/' 之后、最后一个 '.' 起始的后缀（含点）。
func extOf(name string) string {
	for i := len(name) - 1; i >= 0; i-- {
		switch name[i] {
		case '.':
			return name[i:]
		case '/':
			return ""
		}
	}
	return ""
}

// contentTypeFor 返回压缩响应用的 Content-Type。
func contentTypeFor(fileName string) string {
	ext := strings.ToLower(extOf(fileName))
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	if ct, ok := contentTypeByExt[ext]; ok {
		return ct
	}
	return "application/octet-stream"
}

// addVary 保证响应带 Vary: Accept-Encoding，同时不覆盖其它已有维度。
// 未压缩的原始响应也要带，否则中间缓存可能把 gzip 版本复用给不支持的客户端。
func addVary(header http.Header) {
	for _, value := range header.Values("Vary") {
		if strings.Contains(strings.ToLower(value), "accept-encoding") {
			return
		}
	}
	header.Add("Vary", varyAcceptEncoding)
}

// acceptsGzip 按 RFC 7231 解析 Accept-Encoding，q=0 表示明确拒绝，
// "*" 表示接受任意编码。
func acceptsGzip(r *http.Request) bool {
	for _, token := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		name, params, _ := strings.Cut(token, ";")
		name = strings.TrimSpace(name)
		if !strings.EqualFold(name, "gzip") && name != "*" {
			continue
		}
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			key, value, found := strings.Cut(strings.TrimSpace(param), "=")
			if !found || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
				q = parsed
			}
		}
		if q > 0 {
			return true
		}
	}
	return false
}

// gzipCache 是有界的 LRU。key 由资源名 + 大小 + mtime 组成，所以开发模式下
// 磁盘 dist 重新构建后旧产物自然失效，嵌入资源则永远命中。
type gzipCache struct {
	mu       sync.Mutex
	maxBytes int
	curBytes int
	entries  map[string]*list.Element
	order    *list.List // front = 最近使用
}

type gzipEntry struct {
	key         string
	data        []byte
	contentType string
}

func newGzipCache(maxBytes int) *gzipCache {
	return &gzipCache{
		maxBytes: maxBytes,
		entries:  make(map[string]*list.Element),
		order:    list.New(),
	}
}

func (c *gzipCache) get(key string) (*gzipEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*gzipEntry), true
}

func (c *gzipCache) put(entry *gzipEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[entry.key]; ok {
		c.curBytes += len(entry.data) - len(el.Value.(*gzipEntry).data)
		el.Value = entry
		c.order.MoveToFront(el)
	} else {
		c.entries[entry.key] = c.order.PushFront(entry)
		c.curBytes += len(entry.data)
	}
	// 至少保留一个条目：单个超大资源不应被自己的预算反复驱逐。
	for c.curBytes > c.maxBytes && c.order.Len() > 1 {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		evicted := oldest.Value.(*gzipEntry)
		c.curBytes -= len(evicted.data)
		c.order.Remove(oldest)
		delete(c.entries, evicted.key)
	}
}

func (c *gzipCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

var gzipWriterPool = sync.Pool{
	New: func() any { return gzip.NewWriter(nil) },
}

// gzipCompress 复用 gzip.Writer（Reset 会清掉上一次的状态与错误）。
func gzipCompress(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(len(raw)/3 + 64)
	zw := gzipWriterPool.Get().(*gzip.Writer)
	zw.Reset(&buf)
	_, writeErr := zw.Write(raw)
	closeErr := zw.Close()
	gzipWriterPool.Put(zw)
	if writeErr != nil {
		return nil, writeErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return buf.Bytes(), nil
}

// gzipCacheKey 以资源身份为 key，让磁盘 dist 重建后旧压缩产物自动失效。
func gzipCacheKey(name string, size int64, modUnixNano int64) string {
	return name + "|" + strconv.FormatInt(size, 10) + "|" + strconv.FormatInt(modUnixNano, 10)
}
