package fab

import (
	"compress/gzip"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzips = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}

// compress gzips the text h serves to clients that accept it. Everything
// else passes through: images, fonts, downloads, partial content and event
// streams, which must reach the browser as they are flushed.
func compress(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodHead || !acceptsGzip(r) {
			h.ServeHTTP(w, r)
			return
		}
		z := &gzipResponse{ResponseWriter: w}
		h.ServeHTTP(z, r)
		// Not deferred: a handler that panics to abort its response must
		// not leave a complete gzip stream behind.
		if z.gz != nil {
			z.gz.Close()
			gzips.Put(z.gz)
		}
	})
}

func acceptsGzip(r *http.Request) bool {
	for _, coding := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		name, params, _ := strings.Cut(coding, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(params)), "q=")
		if !ok {
			return true
		}
		weight, err := strconv.ParseFloat(q, 64)
		return err == nil && weight > 0
	}
	return false
}

func compressible(h http.Header) bool {
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		return false
	}
	typ, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	switch typ {
	case "text/event-stream":
		return false
	case "application/json", "application/javascript":
		return true
	}
	return strings.HasPrefix(typ, "text/")
}

// gzipResponse decides once, from the headers its handler sends.
type gzipResponse struct {
	http.ResponseWriter
	wrote bool
	gz    *gzip.Writer // nil: pass through
}

// Unwrap gives http.ResponseController the write deadline.
func (z *gzipResponse) Unwrap() http.ResponseWriter { return z.ResponseWriter }

func (z *gzipResponse) WriteHeader(status int) {
	if !z.wrote && status >= 200 {
		z.wrote = true
		h := z.Header()
		if status != http.StatusNoContent && status != http.StatusNotModified && compressible(h) {
			h.Set("Content-Encoding", "gzip")
			h.Del("Content-Length")
			h.Del("Accept-Ranges") // ranges are of the plain bytes
			z.gz = gzips.Get().(*gzip.Writer)
			z.gz.Reset(z.ResponseWriter)
		}
	}
	z.ResponseWriter.WriteHeader(status)
}

func (z *gzipResponse) Write(b []byte) (int, error) {
	if !z.wrote {
		z.WriteHeader(http.StatusOK)
	}
	if z.gz != nil {
		return z.gz.Write(b)
	}
	return z.ResponseWriter.Write(b)
}

func (z *gzipResponse) Flush() { z.FlushError() }

// FlushError is what http.ResponseController calls. With Flush alone it
// would report success to a stream whose reader is gone or too slow.
func (z *gzipResponse) FlushError() error {
	if !z.wrote {
		z.WriteHeader(http.StatusOK)
	}
	if z.gz != nil {
		if err := z.gz.Flush(); err != nil {
			return err
		}
	}
	return http.NewResponseController(z.ResponseWriter).Flush()
}
