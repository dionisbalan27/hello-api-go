package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Note adalah data yang disimpan di PostgreSQL (tabel notes).
type Note struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

type createNoteRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

const maxTitleLen = 100

var errNoteNotFound = errors.New("note not found")

// NoteStore memisahkan handler HTTP dari penyimpanan: pgNoteStore untuk
// PostgreSQL di Azure, memNoteStore untuk jalan lokal tanpa DB dan untuk test.
type NoteStore interface {
	List(ctx context.Context) ([]Note, error)
	Create(ctx context.Context, title, body string) (Note, error)
	Get(ctx context.Context, id int64) (Note, error)
	Delete(ctx context.Context, id int64) error
	Ping(ctx context.Context) error
}

// --- PostgreSQL ---

const notesSchema = `
CREATE TABLE IF NOT EXISTS notes (
	id         BIGSERIAL PRIMARY KEY,
	title      TEXT        NOT NULL,
	body       TEXT        NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`

type pgNoteStore struct {
	pool *pgxpool.Pool
}

// newPGNoteStore membuka pool koneksi dari DATABASE_URL dan memastikan tabel ada.
// Migrasi sederhana ini aman dijalankan berulang (IF NOT EXISTS) oleh satu replika dev.
func newPGNoteStore(ctx context.Context, databaseURL string) (*pgNoteStore, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	if _, err := pool.Exec(ctx, notesSchema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate notes: %w", err)
	}
	return &pgNoteStore{pool: pool}, nil
}

func (s *pgNoteStore) Close() { s.pool.Close() }

func (s *pgNoteStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *pgNoteStore) List(ctx context.Context) ([]Note, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, title, body, created_at FROM notes ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notes := []Note{}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Title, &n.Body, &n.CreatedAt); err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	return notes, rows.Err()
}

func (s *pgNoteStore) Create(ctx context.Context, title, body string) (Note, error) {
	var n Note
	err := s.pool.QueryRow(ctx,
		`INSERT INTO notes (title, body) VALUES ($1, $2) RETURNING id, title, body, created_at`,
		title, body).Scan(&n.ID, &n.Title, &n.Body, &n.CreatedAt)
	return n, err
}

func (s *pgNoteStore) Get(ctx context.Context, id int64) (Note, error) {
	var n Note
	err := s.pool.QueryRow(ctx,
		`SELECT id, title, body, created_at FROM notes WHERE id = $1`, id).
		Scan(&n.ID, &n.Title, &n.Body, &n.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Note{}, errNoteNotFound
	}
	return n, err
}

func (s *pgNoteStore) Delete(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM notes WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNoteNotFound
	}
	return nil
}

// --- In-memory (lokal tanpa DB, dan test) ---

type memNoteStore struct {
	mu     sync.Mutex
	nextID int64
	notes  map[int64]Note
}

func newMemNoteStore() *memNoteStore {
	return &memNoteStore{nextID: 1, notes: map[int64]Note{}}
}

func (s *memNoteStore) Ping(context.Context) error { return nil }

func (s *memNoteStore) List(context.Context) ([]Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	notes := make([]Note, 0, len(s.notes))
	for _, n := range s.notes {
		notes = append(notes, n)
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].ID > notes[j].ID })
	return notes, nil
}

func (s *memNoteStore) Create(_ context.Context, title, body string) (Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := Note{ID: s.nextID, Title: title, Body: body, CreatedAt: time.Now().UTC()}
	s.nextID++
	s.notes[n.ID] = n
	return n, nil
}

func (s *memNoteStore) Get(_ context.Context, id int64) (Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notes[id]
	if !ok {
		return Note{}, errNoteNotFound
	}
	return n, nil
}

func (s *memNoteStore) Delete(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.notes[id]; !ok {
		return errNoteNotFound
	}
	delete(s.notes, id)
	return nil
}

// --- HTTP ---

type noteHandler struct {
	store NoteStore
}

func (h noteHandler) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /notes", h.list)
	mux.HandleFunc("POST /notes", h.create)
	mux.HandleFunc("GET /notes/{id}", h.get)
	mux.HandleFunc("DELETE /notes/{id}", h.delete)
	mux.HandleFunc("GET /health/db", h.healthDB)
}

func (h noteHandler) list(w http.ResponseWriter, r *http.Request) {
	notes, err := h.store.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "gagal membaca notes")
		return
	}
	writeJSON(w, http.StatusOK, notes)
}

func (h noteHandler) create(w http.ResponseWriter, r *http.Request) {
	var req createNoteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "body harus JSON {title, body}")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > maxTitleLen {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("title wajib diisi, maksimal %d karakter", maxTitleLen))
		return
	}
	n, err := h.store.Create(r.Context(), req.Title, req.Body)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "gagal menyimpan note")
		return
	}
	w.Header().Set("Location", "/notes/"+strconv.FormatInt(n.ID, 10))
	writeJSON(w, http.StatusCreated, n)
}

func (h noteHandler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	n, err := h.store.Get(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (h noteHandler) delete(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	if err := h.store.Delete(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// healthDB memeriksa koneksi DB. Dipisah dari /health (probe liveness) supaya
// gangguan DB tidak membuat container di-restart terus-menerus.
func (h noteHandler) healthDB(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := h.store.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"db": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"db": "ok"})
}

func noteID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "note tidak ditemukan")
		return 0, false
	}
	return id, true
}

func writeStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoteNotFound) {
		writeError(w, http.StatusNotFound, "note tidak ditemukan")
		return
	}
	writeError(w, http.StatusInternalServerError, "gagal mengakses note")
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
