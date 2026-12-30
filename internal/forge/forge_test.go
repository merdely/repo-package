package forge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// serve answers the package's requests in memory, without a network.
func serve(t *testing.T, h http.Handler) {
	old := Client.Transport
	Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Result(), nil
	})
	t.Cleanup(func() { Client.Transport = old })
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRelease(t *testing.T) {
	var auth string
	serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v2","assets":[{"name":"a","browser_download_url":"u","digest":"sha256:ab"},{"name":"b","browser_download_url":"u","digest":null}]}`)
		case "/repos/o/r/releases":
			fmt.Fprint(w, `[{"tag_name":"vdev-v3"},{"tag_name":"v4","prerelease":true},{"tag_name":"v1.5"},{"tag_name":"v1.4"}]`)
		case "/repos/o/limited/releases/latest":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(403)
		default:
			w.WriteHeader(404)
		}
	}))
	g := &GitHub{BaseURL: "http://forge.test", Token: "tok"}
	ctx := context.Background()
	r, err := g.Release(ctx, "o", "r", "")
	if err != nil || r.Tag != "v2" || r.Assets[0].SHA256 != "ab" || r.Assets[1].SHA256 != "" || auth != "Bearer tok" {
		t.Fatalf("%+v %v %q", r, err, auth)
	}
	if r, err = g.Release(ctx, "o", "r", `v[0-9].*`); err != nil || r.Tag != "v1.5" {
		t.Fatalf("search: %+v %v", r, err)
	}
	if _, err = g.Release(ctx, "o", "r", "x"); err == nil {
		t.Error("unmatched search accepted")
	}
	if _, err = g.Release(ctx, "o", "none", ""); err == nil || !strings.Contains(err.Error(), "no releases") {
		t.Errorf("404: %v", err)
	}
	if _, err = g.Release(ctx, "o", "limited", ""); err == nil || !strings.Contains(err.Error(), "GITHUB_TOKEN") {
		t.Errorf("rate limit: %v", err)
	}
}

func TestDownload(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("token sent to the download server")
		}
		if r.URL.Path == "/bad" {
			w.WriteHeader(403)
		}
		fmt.Fprint(w, "data")
	}))
	ctx, dir := context.Background(), t.TempDir()
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("data")))
	p, err := Download(ctx, Asset{Name: "f.deb", URL: "http://forge.test" + "/f", SHA256: sum}, dir)
	if b, _ := os.ReadFile(p); err != nil || string(b) != "data" || !strings.HasSuffix(p, "/f.deb") {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := Download(ctx, Asset{Name: "f", URL: "http://forge.test" + "/bad"}, dir); err == nil {
		t.Error("HTTP error accepted")
	}
	if _, err := Download(ctx, Asset{Name: "f", URL: "http://forge.test" + "/f", SHA256: "00"}, dir); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Errorf("mismatch: %v", err)
	}
}

func TestNewUnsupported(t *testing.T) {
	if _, err := New("codeberg.org"); err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Error(err)
	}
}
