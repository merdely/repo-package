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

// New returns the client for a forge host name.
func New(host string) (Forge, error) {
	if host == "github.com" {
		return &GitHub{BaseURL: "https://api.github.com", Token: os.Getenv("GITHUB_TOKEN")}, nil
	}
	return nil, fmt.Errorf("%s is not supported yet (only github.com)", host)
}

// Client makes all requests. Tests replace its transport.
var Client = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: t}
}()

// GitHub is the GitHub releases API.
type GitHub struct {
	BaseURL, Token string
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
func (g *GitHub) Release(ctx context.Context, owner, repo, search string) (Release, error) {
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
	if err := g.get(ctx, base+"?per_page=100", &all); err != nil {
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

func (g *GitHub) get(ctx context.Context, url string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "repo-package")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	resp, err := Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errors.New("no such repo, or it has no releases")
	case resp.Header.Get("X-RateLimit-Remaining") == "0" && resp.StatusCode/100 == 4:
		return errors.New("GitHub API rate limit reached; set GITHUB_TOKEN or try later")
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("GitHub API answered %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return fmt.Errorf("unreadable GitHub API answer: %w", err)
	}
	return nil
}

// Download saves the asset in a new directory under dir and checks its digest.
func Download(ctx context.Context, a Asset, dir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "repo-package")
	resp, err := Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download of %s: server answered %s", a.Name, resp.Status)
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
		return "", fmt.Errorf("download of %s: %w", a.Name, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); a.SHA256 != "" && !strings.EqualFold(got, a.SHA256) {
		return "", fmt.Errorf("%s: checksum mismatch (got %s, release says %s)", a.Name, got, a.SHA256)
	}
	return path, nil
}
