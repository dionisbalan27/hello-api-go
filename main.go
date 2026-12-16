package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"
)

// Spesifikasi OpenAPI disajikan di /openapi.json dan dipakai Bicep (loadTextContent)
// untuk mengimpor API ke Azure API Management, jadi satu sumber untuk keduanya.
//
//go:embed openapi.json
var openAPISpec []byte

type helloResponse struct {
	Message     string    `json:"message"`
	Service     string    `json:"service"`
	Environment string    `json:"environment"`
	Time        time.Time `json:"time"`
}

func newRouter(store NoteStore) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", helloHandler)
	mux.HandleFunc("GET /health", healthHandler)
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(openAPISpec)
	})
	noteHandler{store: store}.register(mux)
	return mux
}

func helloHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, helloResponse{
		Message:     "Hello World",
		Service:     "hello-api-go",
		Environment: env("APP_ENV", "local"),
		Time:        time.Now().UTC(),
	})
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "OK"})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// newStore memilih penyimpanan: PostgreSQL bila DATABASE_URL diisi (di Azure
// nilainya datang dari Key Vault lewat secret container app), selain itu memori.
func newStore(ctx context.Context) (NoteStore, func()) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Printf("DATABASE_URL kosong, notes disimpan di memori")
		return newMemNoteStore(), func() {}
	}
	store, err := newPGNoteStore(ctx, databaseURL)
	if err != nil {
		log.Fatalf("postgres: %v", err)
	}
	log.Printf("notes disimpan di PostgreSQL")
	return store, store.Close
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	store, closeStore := newStore(ctx)
	cancel()
	defer closeStore()

	addr := ":" + env("PORT", "3000")
	log.Printf("hello-api-go listening on %s", addr)
	if err := http.ListenAndServe(addr, newRouter(store)); err != nil {
		log.Fatal(err)
	}
}
