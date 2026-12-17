package fab

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Keep the loopback receiver with its exporter, not with serve. Even while
// serve is down, the CLI can drain its queues and never sends telemetry
// to a newly reused port. A bind failure simply leaves the session alone.
func receiveChief(o HoldOptions, info *HolderInfo) ([]string, func()) {
	if o.Housekeeping || !strings.HasPrefix(o.Name, chiefPrefix) {
		return nil, func() {}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, func() {}
	}
	info.DisplayPort = ln.Addr().(*net.TCPAddr).Port
	info.DisplayKey = rand.Text()
	key, export := info.DisplayKey, rand.Text()
	var d chiefDisplay
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/{signal}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Display") != export {
			w.WriteHeader(403)
			return
		}
		if data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20)); err == nil {
			d.ingest(r.URL.Path, data)
		}
		// Empty Export*ServiceResponse. Don't invite retries on drops.
		w.Header().Set("Content-Type", "application/x-protobuf")
	})
	mux.HandleFunc("/display", func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("X-Agent")
		if r.Header.Get("X-Display") != key || h == "" {
			w.WriteHeader(403)
			return
		}
		d.mu.Lock()
		if r.Method == "POST" && d.handle == "" {
			d.handle = h
		}
		match := d.handle == h
		if generation := r.Header.Get("X-Retry"); match && r.Method == "POST" && generation > d.generation {
			failed, err := time.Parse(timeFormat, generation)
			next, _ := strconv.Atoi(r.Header.Get("X-Next-Step"))
			if err == nil && next > 0 {
				d.retry(generation, uint64(failed.UnixNano()), next)
			}
		}
		d.mu.Unlock()
		if !match {
			w.WriteHeader(403)
			return
		}
		writeJSON(w, 200, d.snapshot())
	})
	srv := &http.Server{Handler: mux, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 30 * time.Second}
	go srv.Serve(ln)
	base := "http://" + ln.Addr().String()
	return []string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=" + base + "/v1/traces",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=" + base + "/v1/logs",
		"OTEL_EXPORTER_OTLP_HEADERS=X-Display=" + export,
		"OTEL_EXPORTER_OTLP_TRACES_LIVE=1",
	}, func() { srv.Close() }
}

var displayClient = &http.Client{Timeout: 250 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (i HolderInfo) display(ctx context.Context, method, handle string) (displayFrame, bool) {
	return i.requestDisplay(ctx, method, handle, "", 0)
}

func (i HolderInfo) requestDisplay(ctx context.Context, method, handle, generation string, next int) (displayFrame, bool) {
	var f displayFrame
	if i.DisplayPort == 0 || i.DisplayKey == "" {
		return f, false
	}
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d/display", i.DisplayPort), nil)
	if err != nil {
		return f, false
	}
	req.Header.Set("X-Agent", handle)
	req.Header.Set("X-Display", i.DisplayKey)
	if generation != "" {
		req.Header.Set("X-Retry", generation)
		req.Header.Set("X-Next-Step", strconv.Itoa(next))
	}
	res, err := displayClient.Do(req)
	if err != nil {
		return f, false
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&f) != nil {
		return displayFrame{}, false
	}
	return f, true
}
