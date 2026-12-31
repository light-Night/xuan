package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEmbedderRejectsNonLoopback(t *testing.T) {
	for _, tc := range []struct{ url, model string }{
		{"http://example.invalid", "m"},
		{"http://127.0.0.1:11434/api", "m"},
		{"http://127.0.0.1:11434", ""},
		{"http://user@127.0.0.1:11434", "m"},
		{"ftp://127.0.0.1:11434", "m"},
	} {
		if _, err := NewEmbedder(tc.url, tc.model); !errors.Is(err, ErrConfig) {
			t.Errorf("NewEmbedder(%q, %q) = %v, want ErrConfig", tc.url, tc.model, err)
		}
	}
	emb, err := NewEmbedder("http://127.0.0.1:11434/", "embeddinggemma-2:740m")
	if err != nil || emb.Model() != "embeddinggemma-2:740m" {
		t.Fatalf("valid loopback rejected: %v", err)
	}
}

func TestEmbedderContract(t *testing.T) {
	var body struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/embed" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("content type = %q", ct)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		fmt.Fprint(w, `{"embeddings":[[0.1,0.2],[0.3,0.4]]}`)
	}))
	defer mock.Close()
	emb, err := NewEmbedder(mock.URL, "m")
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := emb.Embed(t.Context(), []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[1][0] != float32(0.3) || vecs[1][1] != float32(0.4) {
		t.Fatalf("Embed = %v, %v", vecs, err)
	}
	if body.Model != "m" || len(body.Input) != 2 || body.Input[0] != "a" || body.Input[1] != "b" {
		t.Fatalf("request body = %+v", body)
	}
	if vecs, err := emb.Embed(t.Context(), nil); err != nil || vecs != nil {
		t.Fatalf("empty input = %v, %v", vecs, err)
	}
}

func TestEmbedderFailures(t *testing.T) {
	serve := func(status int, body string) (*Embedder, func()) {
		mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if status != 0 {
				w.WriteHeader(status)
			}
			fmt.Fprint(w, body)
		}))
		emb, err := NewEmbedder(mock.URL, "m")
		if err != nil {
			mock.Close()
			t.Fatal(err)
		}
		return emb, mock.Close
	}

	sizeMismatch, closeA := serve(0, `{"embeddings":[[0.1]]}`)
	defer closeA()
	if _, err := sizeMismatch.Embed(t.Context(), []string{"a", "b"}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("count mismatch = %v", err)
	}

	emptyVec, closeB := serve(0, `{"embeddings":[[]]}`)
	defer closeB()
	if _, err := emptyVec.Embed(t.Context(), []string{"a"}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("empty vector = %v", err)
	}

	badStatus, closeC := serve(http.StatusInternalServerError, "boom")
	defer closeC()
	if _, err := badStatus.Embed(t.Context(), []string{"a"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("500 = %v", err)
	}

	dead, err := NewEmbedder("http://127.0.0.1:1", "m")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dead.Embed(t.Context(), []string{"a"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unreachable = %v", err)
	}
	if _, err := dead.Embed(t.Context(), make([]string, maxEmbedTexts+1)); !errors.Is(err, ErrRequest) {
		t.Fatalf("oversized batch = %v", err)
	}
}
