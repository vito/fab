package fab

import (
	_ "embed"
	"encoding/json"
	"log"
	"net/http"
)

//go:embed index.html
var indexHTML []byte

// Handler serves the index: GET /v1/sessions as JSON, and GET / as a static
// page that renders it.
func Handler(st *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		sessions, err := st.List(r.Context(), Query{
			State: r.URL.Query().Get("state"),
			Q:     r.URL.Query().Get("q"),
		})
		if err != nil {
			log.Printf("list sessions: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(struct {
			Sessions []Session `json:"sessions"`
		}{sessions})
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	return mux
}
