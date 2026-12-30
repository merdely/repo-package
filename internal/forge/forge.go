// Package forge talks to the sites that host releases.
package forge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Asset is one file of a release. SHA256 is empty when the forge gives none.
type Asset struct {
	Name, URL, SHA256 string
}

// Release is a published release.
type Release struct {
	Tag    string
	Assets []Asset
}

// Forge finds releases. search is an optional regex for the whole tag name.
type Forge interface {
	Release(ctx context.Context, owner, repo, search string) (Release, error)
}

// New returns the client for a site. Any site that is not a known other kind is
// taken to run Gitea or Forgejo, as Codeberg and most self-hosted ones do.
func New(host string) (Forge, error) {
	switch host {
	case "github.com":
		return &API{Site: "GitHub", BaseURL: "https://api.github.com", ListQuery: "per_page=100",
			Token: os.Getenv("GITHUB_TOKEN")}, nil
	case "gitlab.com", "bitbucket.org":
		return nil, fmt.Errorf("%s is not supported yet (GitHub, Codeberg, Gitea and Forgejo are)", host)
	}
	return &API{Site: host, BaseURL: "https://" + host + "/api/v1", ListQuery: "limit=50"}, nil
}

// Client makes all requests. Tests replace its transport.
var Client = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: t}
}()

// retryDelay is the first pause between attempts; it doubles each time.
var retryDelay = time.Second

// temporary marks an error that may go away by itself.
type temporary struct{ error }

func (t temporary) Unwrap() error { return t.error }

// retry runs f up to four times while it fails with a temporary error.
func retry(ctx context.Context, f func() error) error {
	delay := retryDelay
	for attempt := 1; ; attempt++ {
		err := f()
		var t temporary
		if err == nil || attempt == 4 || ctx.Err() != nil || !errors.As(err, &t) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// send makes a request. Its errors name only the server: download URLs are
// very long and contain temporary credentials.
func send(req *http.Request) (*http.Response, error) {
	resp, err := Client.Do(req)
	if err != nil {
		where := req.URL.Host
		var ue *url.Error
		if errors.As(err, &ue) {
			if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
				where = u.Host // after redirects
			}
			err = ue.Err
		}
		return nil, temporary{fmt.Errorf("this machine could not reach %s: %w", where, err)}
	}
	return resp, nil
}

// statusError is temporary for the server's own trouble only.
func statusError(resp *http.Response, format string, a ...any) error {
	err := fmt.Errorf(format, a...)
	if resp.StatusCode >= 500 {
		return temporary{err}
	}
	return err
}

// API is the releases API of GitHub, which Gitea and Forgejo share.
type API struct {
	Site      string // name for messages
	BaseURL   string
	ListQuery string // asks for as many releases as the site allows
	Token     string // optional; sent to BaseURL only
}

type ghRelease struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

// Release returns the latest release, or the newest one whose tag matches search.
func (g *API) Release(ctx context.Context, owner, repo, search string) (Release, error) {
	base := g.BaseURL + "/repos/" + owner + "/" + repo + "/releases"
	if search == "" {
		var r ghRelease
		if err := g.get(ctx, base+"/latest", &r); err != nil {
			return Release{}, err
		}
		return r.convert(), nil
	}
	re, err := regexp.Compile("^(?:" + search + ")$")
	if err != nil {
		return Release{}, fmt.Errorf("bad release_search: %w", err)
	}
	var all []ghRelease
	if err := g.get(ctx, base+"?"+g.ListQuery, &all); err != nil {
		return Release{}, err
	}
	for _, r := range all {
		if !r.Draft && !r.Prerelease && re.MatchString(r.Tag) {
			return r.convert(), nil
		}
	}
	return Release{}, fmt.Errorf("no recent release tag matches %q", search)
}

func (r ghRelease) convert() Release {
	out := Release{Tag: r.Tag}
	for _, a := range r.Assets {
		sum, ok := strings.CutPrefix(a.Digest, "sha256:")
		if !ok {
			sum = ""
		}
		out.Assets = append(out.Assets, Asset{Name: a.Name, URL: a.URL, SHA256: sum})
	}
	return out
}

func (g *API) get(ctx context.Context, url string, into any) error {
	return retry(ctx, func() error { return g.getOnce(ctx, url, into) })
}

func (g *API) getOnce(ctx context.Context, url string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "repo-package")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	resp, err := send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s has no such repo, or it has no releases", g.Site)
	case resp.Header.Get("X-RateLimit-Remaining") == "0" && resp.StatusCode/100 == 4:
		return errors.New("GitHub API rate limit reached; set GITHUB_TOKEN or try later")
	case resp.StatusCode != http.StatusOK:
		return statusError(resp, "%s answered %s", g.Site, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return fmt.Errorf("unreadable answer from %s (is it a Gitea or Forgejo site?): %w", g.Site, err)
	}
	return nil
}

// Download saves the asset in a new directory under dir and checks its digest.
func Download(ctx context.Context, a Asset, dir string) (path string, err error) {
	err = retry(ctx, func() error {
		path, err = downloadOnce(ctx, a, dir)
		return err
	})
	return path, err
}

func downloadOnce(ctx context.Context, a Asset, dir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "repo-package")
	resp, err := send(req)
	if err != nil {
		return "", fmt.Errorf("download of %s: %w", a.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp, "download of %s: server answered %s", a.Name, resp.Status)
	}
	sub, err := os.MkdirTemp(dir, "dl-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(sub, filepath.Base(a.Name))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", temporary{fmt.Errorf("download of %s: %w", a.Name, err)}
	}
	if got := hex.EncodeToString(h.Sum(nil)); a.SHA256 != "" && !strings.EqualFold(got, a.SHA256) {
		return "", fmt.Errorf("%s: checksum mismatch (got %s, release says %s)", a.Name, got, a.SHA256)
	}
	return path, nil
}
