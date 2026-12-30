package forge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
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
	g := &API{BaseURL: "http://forge.test", Token: "tok"}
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

func TestSites(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	var asked []string
	serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String()+" "+r.Header.Get("Authorization"))
		if strings.Contains(r.URL.Path, "/html/") {
			fmt.Fprint(w, "<html>")
			return
		}
		one := `{"tag_name":"v1.2","draft":false,"prerelease":false,"assets":[{"id":1,"name":"a.deb","size":3,"browser_download_url":"https://codeberg.org/o/r/releases/download/v1.2/a.deb"}]}`
		if !strings.HasSuffix(r.URL.Path, "/latest") {
			one = "[" + one + "]"
		}
		fmt.Fprint(w, one)
	}))
	for _, c := range []struct{ host, search, want string }{
		{"github.com", "", "https://api.github.com/repos/o/r/releases/latest Bearer secret"},
		{"github.com", "v1.*", "https://api.github.com/repos/o/r/releases?per_page=100 Bearer secret"},
		{"codeberg.org", "", "https://codeberg.org/api/v1/repos/o/r/releases/latest "},
		{"git.example.com:3000", "v1.*", "https://git.example.com:3000/api/v1/repos/o/r/releases?limit=50 "},
	} {
		asked = nil
		f, err := New(c.host)
		if err != nil {
			t.Fatal(err)
		}
		r, err := f.Release(context.Background(), "o", "r", c.search)
		if err != nil || r.Tag != "v1.2" || r.Assets[0].Name != "a.deb" || len(asked) != 1 || asked[0] != c.want {
			t.Errorf("%s: %+v %v, asked %q", c.host, r, err, asked)
		}
	}
	f, _ := New("blog.example.com")
	if _, err := f.Release(context.Background(), "html", "r", ""); err == nil || !strings.Contains(err.Error(), "is it a Gitea") {
		t.Errorf("not a forge: %v", err)
	}
	if _, err := New("gitlab.com"); err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Error(err)
	}
}

func TestNetworkTroubleIsRetried(t *testing.T) {
	oldT, oldD := Client.Transport, retryDelay
	t.Cleanup(func() { Client.Transport, retryDelay = oldT, oldD })
	retryDelay = 0
	calls, failures, status := 0, 0, 200
	Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if calls++; calls <= failures {
			return nil, &net.DNSError{Err: "i/o timeout", Name: r.URL.Host, IsTimeout: true}
		}
		w := httptest.NewRecorder()
		w.WriteHeader(status)
		fmt.Fprint(w, `{"tag_name":"v1"}`)
		return w.Result(), nil
	})
	ctx, a := context.Background(), Asset{Name: "f.deb", URL: "https://dl.test/f?sig=SECRET"}
	try := func(fail, code int) (int, error) {
		calls, failures, status = 0, fail, code
		_, err := Download(ctx, a, t.TempDir())
		return calls, err
	}
	if n, err := try(2, 200); err != nil || n != 3 {
		t.Errorf("two failures: %d calls, %v", n, err)
	}
	n, err := try(99, 200)
	if err == nil || n != 4 || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "this machine could not reach dl.test") {
		t.Errorf("lasting failure: %d calls, %v", n, err)
	}
	if n, err := try(0, 503); err == nil || n != 4 {
		t.Errorf("server trouble: %d calls, %v", n, err)
	}
	if n, err := try(0, 404); err == nil || n != 1 {
		t.Errorf("a definite answer must not be retried: %d calls, %v", n, err)
	}
	calls, failures, status = 0, 2, 200
	if r, err := (&API{BaseURL: "https://api.test"}).Release(ctx, "o", "r", ""); err != nil || r.Tag != "v1" {
		t.Errorf("API: %+v %v", r, err)
	}
}
