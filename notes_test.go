package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func doJSON(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Buffer
	if body != "" {
		rdr = bytes.NewBufferString(body)
	} else {
		rdr = &bytes.Buffer{}
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestNotesCRUD(t *testing.T) {
	h := newRouter(newMemNoteStore())

	rec := doJSON(t, h, http.MethodGet, "/notes", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("list kosong: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/notes", `{"title":"  belajar azure ","body":"container apps"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created Note
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID != 1 || created.Title != "belajar azure" || created.Body != "container apps" {
		t.Fatalf("created = %+v", created)
	}
	if loc := rec.Header().Get("Location"); loc != "/notes/1" {
		t.Fatalf("Location = %q", loc)
	}

	rec = doJSON(t, h, http.MethodGet, "/notes/1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get: %d", rec.Code)
	}

	doJSON(t, h, http.MethodPost, "/notes", `{"title":"kedua"}`)
	rec = doJSON(t, h, http.MethodGet, "/notes", "")
	var list []Note
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != 2 || list[1].ID != 1 {
		t.Fatalf("list harus urut id menurun: %+v", list)
	}

	rec = doJSON(t, h, http.MethodDelete, "/notes/1", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/notes/1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get setelah delete: %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/notes/1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete dua kali: %d", rec.Code)
	}
}

func TestNotesValidation(t *testing.T) {
	h := newRouter(newMemNoteStore())
	cases := []struct {
		name string
		body string
	}{
		{"bukan json", `{`},
		{"title kosong", `{"title":"   "}`},
		{"title terlalu panjang", `{"title":"` + strings.Repeat("a", maxTitleLen+1) + `"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := doJSON(t, h, http.MethodPost, "/notes", c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
	for _, path := range []string{"/notes/abc", "/notes/0", "/notes/-1"} {
		if rec := doJSON(t, h, http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", path, rec.Code)
		}
	}
}

func TestHealthDB(t *testing.T) {
	rec := doJSON(t, newRouter(newMemNoteStore()), http.MethodGet, "/health/db", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"db":"ok"`) {
		t.Fatalf("health db: %d %s", rec.Code, rec.Body.String())
	}
}

// TestPGNoteStore hanya jalan bila TEST_DATABASE_URL diisi, misalnya
// TEST_DATABASE_URL=postgres://user:pass@localhost:5432/app?sslmode=disable go test ./...
func TestPGNoteStore(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL kosong")
	}
	ctx := context.Background()
	store, err := newPGNoteStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	n, err := store.Create(ctx, "pg test", "isi")
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, n.ID)
	if err != nil || got.Title != "pg test" {
		t.Fatalf("get: %v %+v", err, got)
	}
	list, err := store.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, item := range list {
		if item.ID == n.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("list tidak memuat id %d", n.ID)
	}
	if err := store.Delete(ctx, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, n.ID); err != errNoteNotFound {
		t.Fatalf("setelah delete err = %v", err)
	}
	if err := store.Delete(ctx, n.ID); err != errNoteNotFound {
		t.Fatalf("delete kedua err = %v", err)
	}
}

func TestPGNoteStoreInvalidURL(t *testing.T) {
	if _, err := newPGNoteStore(context.Background(), "://bukan-url"); err == nil {
		t.Fatal("URL tidak valid harus gagal")
	}
}
