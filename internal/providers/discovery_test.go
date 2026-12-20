package providers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestInstalledUsesLocalTagsOnly(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/tags" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected discovery request")
		}
		fmt.Fprint(w, `{"models":[{"name":"a:latest"},{"name":"qwen3.5:9b-mlx"},{"name":"a:latest"},
			{"name":"remote","remote_host":"example.invalid"},{"name":"a:cloud"},{"name":"bad tag"}]}`)
	}))
	defer mock.Close()
	model := LocalEndpoint("test")
	model.BaseURL = mock.URL + "/"
	base, tags, err := Installed(t.Context(), []Endpoint{model})
	if err != nil || base != mock.URL || !slices.Equal(tags, []string{"qwen3.5:9b-mlx", "a:latest"}) {
		t.Fatal(base, tags, err)
	}
	redirect := httptest.NewServer(http.RedirectHandler(mock.URL+"/api/tags", 302))
	defer redirect.Close()
	model.BaseURL = redirect.URL
	if _, _, err := Installed(t.Context(), []Endpoint{model}); err != ErrUpstream {
		t.Fatal("followed redirect", err)
	}
	model.BaseURL = "http://example.invalid"
	if _, _, err := Installed(t.Context(), []Endpoint{model}); err != ErrConfig {
		t.Fatal("accepted remote address", err)
	}
}
