package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Installed queries the first configured Ollama, or the standard local service.
// No caller-supplied discovery URL, proxies, redirects or credential lookups.
func Installed(ctx context.Context, models []Endpoint) (string, []string, error) {
	local := LocalEndpoint("local")
	for _, m := range models {
		if m.Kind == Ollama {
			local = m
			break
		}
	}
	r, err := New([]Endpoint{local}, nil)
	if err != nil {
		return "", nil, err
	}
	defer r.client.CloseIdleConnections()
	base := r.endpoints[0].BaseURL
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/tags", nil)
	if err != nil {
		return "", nil, ErrConfig
	}
	res, err := r.client.Do(req)
	if err != nil {
		return "", nil, ErrUpstream
	}
	defer res.Body.Close()
	var tags struct {
		Models []struct {
			Name        string `json:"name"`
			RemoteHost  string `json:"remote_host"`
			RemoteModel string `json:"remote_model"`
		} `json:"models"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&tags) != nil {
		return "", nil, ErrUpstream
	}
	names := []string{}
	for _, tag := range tags.Models {
		name := tag.Name
		if tag.RemoteHost != "" || tag.RemoteModel != "" || name == "" || len(name) > 256 ||
			strings.Contains(strings.ToLower(name), "cloud") ||
			strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
			continue
		}
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		mlxA, mlxB := strings.HasSuffix(a, "-mlx"), strings.HasSuffix(b, "-mlx")
		if mlxA != mlxB {
			if mlxA {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return base, slices.Compact(names), nil
}
