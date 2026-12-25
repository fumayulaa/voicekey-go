package pluginmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MarketplaceRepo represents a plugin repository discovered via GitHub topic voicekey-plugin.
type MarketplaceRepo struct {
	FullName        string `json:"full_name"`
	Description     string `json:"description"`
	HTMLURL         string `json:"html_url"`
	StargazersCount int    `json:"stargazers_count"`
}

// MarketplaceClient queries GitHub repositories tagged with topic:voicekey-plugin.
type MarketplaceClient struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewMarketplaceClient creates a default GitHub topic search client.
func NewMarketplaceClient() *MarketplaceClient {
	return &MarketplaceClient{
		BaseURL:    "https://api.github.com",
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// Search queries GitHub topic:voicekey-plugin repositories matching query.
func (c *MarketplaceClient) Search(ctx context.Context, query string) ([]MarketplaceRepo, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	q := "topic:voicekey-plugin"
	if strings.TrimSpace(query) != "" {
		q += " " + strings.TrimSpace(query)
	}
	endpoint := fmt.Sprintf("%s/search/repositories?q=%s&sort=stars&order=desc", strings.TrimRight(base, "/"), url.QueryEscape(q))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Google-Agent; +https://developers.google.com/crawling/docs/crawlers-fetchers/google-agent)")

	client := c.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github marketplace search returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Items []MarketplaceRepo `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

// DownloadReleaseAssets downloads manifest.json and plugin.wasm from a GitHub Release into a temporary directory.
func (c *MarketplaceClient) DownloadReleaseAssets(ctx context.Context, repo, ref string) (string, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	relEndpoint := fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(base, "/"), repo)
	if ref != "" && ref != "latest" && ref != "local" {
		relEndpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", strings.TrimRight(base, "/"), repo, url.PathEscape(ref))
	}
	client := c.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relEndpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Google-Agent; +https://developers.google.com/crawling/docs/crawlers-fetchers/google-agent)")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github release lookup %s returned HTTP %d", repo, resp.StatusCode)
	}
	var rel struct {
		Assets []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", err
	}
	var manifestURL, wasmURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case "manifest.json":
			manifestURL = a.BrowserDownloadURL
		case "plugin.wasm":
			wasmURL = a.BrowserDownloadURL
		}
	}
	if manifestURL == "" || wasmURL == "" {
		return "", fmt.Errorf("release %s@%s missing manifest.json or plugin.wasm assets", repo, ref)
	}

	tmpDir, err := os.MkdirTemp("", "vk-gh-plugin-*")
	if err != nil {
		return "", err
	}
	fetchFile := func(rawURL, dst string) error {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		r.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Google-Agent; +https://developers.google.com/crawling/docs/crawlers-fetchers/google-agent)")
		res, err := client.Do(r)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("download %s returned HTTP %d", rawURL, res.StatusCode)
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(f, io.LimitReader(res.Body, 32*1024*1024))
		return err
	}
	if err := fetchFile(manifestURL, filepath.Join(tmpDir, "manifest.json")); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	if err := fetchFile(wasmURL, filepath.Join(tmpDir, "plugin.wasm")); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	return tmpDir, nil
}
