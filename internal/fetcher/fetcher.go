package fetcher

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-rod/rod"
)

const (
	MaxAssetsPerPage = 20 // Limit assets to prevent hanging on heavy pages
)

// PageFetch fetches a single page and returns its content along with discovered links
func PageFetch(ctx context.Context, browser *rod.Browser, targetURL *url.URL, outputDir string) (string, []*url.URL, error) {
	// Store original URL for asset resolution
	originalURL := *targetURL

	// Transform reddit URLs to old.reddit.com for better content capture (before loading)
	if targetURL.Host == "www.reddit.com" || targetURL.Host == "reddit.com" {
		targetURL.Host = "old.reddit.com"
	}

	// Get headless page
	page := browser.MustPage(targetURL.String())

	// Wait for page to load
	page.MustWaitLoad()

	// Embed assets in-place before extracting HTML
	baseURL := &originalURL
	assetsFetched := 0

	// Embed images
	count, err := embedImages(ctx, page, baseURL, assetsFetched)
	if err != nil {
		return "", nil, fmt.Errorf("failed to embed images: %w", err)
	}
	assetsFetched += count
	fmt.Printf("Embedded %d images\n", count)

	// Embed CSS
	count, err = embedCSS(ctx, page, baseURL, assetsFetched)
	if err != nil {
		return "", nil, fmt.Errorf("failed to embed CSS: %w", err)
	}
	assetsFetched += count
	fmt.Printf("Embedded %d CSS files\n", count)

	// Embed scripts
	count, err = embedScripts(ctx, page, baseURL, assetsFetched)
	if err != nil {
		return "", nil, fmt.Errorf("failed to embed scripts: %w", err)
	}
	assetsFetched += count
	fmt.Printf("Embedded %d scripts\n", count)
	fmt.Printf("Total assets embedded: %d\n", assetsFetched)

	// Get HTML content after modifications
	html := page.MustElement("html").MustHTML()

	// Extract all anchor hrefs
	links, err := extractLinks(page)
	if err != nil {
		return "", nil, fmt.Errorf("failed to extract links: %w", err)
	}

	// Close page
	page.MustClose()

	// Write HTML to file
	sanitized := sanitizeFilename(targetURL.String())
	outputPath := filepath.Join(outputDir, sanitized+".html")
	if err := writeFile(outputPath, html); err != nil {
		return "", nil, fmt.Errorf("failed to write output file: %w", err)
	}

	return html, links, nil
}

// extractLinks collects all href attributes from anchor tags on the page
func extractLinks(page *rod.Page) ([]*url.URL, error) {
	elements := page.MustElements("a[href]")
	links := make([]*url.URL, 0, len(elements))

	for _, elem := range elements {
		href, err := elem.Attribute("href")
		if err != nil || href == nil {
			continue
		}

		u, err := url.Parse(*href)
		if err != nil {
			continue
		}

		// Convert relative URLs to absolute
		if !u.IsAbs() {
			baseURL := page.MustInfo().URL
			base, err := url.Parse(baseURL)
			if err != nil {
				continue
			}
			u = base.ResolveReference(u)
		}

		links = append(links, u)
	}

	return links, nil
}

// embedImages finds all img elements and replaces their src with data URIs
func embedImages(ctx context.Context, page *rod.Page, baseURL *url.URL, fetchedSoFar int) (int, error) {
	images := page.MustElements("img[src]")
	fmt.Printf("Found %d img elements\n", len(images))
	fetched := 0
	for _, img := range images {
		if fetchedSoFar+fetched >= MaxAssetsPerPage {
			break
		}

		src, err := img.Attribute("src")
		if err != nil || src == nil {
			continue
		}

		// Skip data URIs
		if strings.HasPrefix(*src, "data:") {
			continue
		}

		// Resolve relative URL
		u, err := url.Parse(*src)
		if err != nil {
			continue
		}
		if !u.IsAbs() {
			u = baseURL.ResolveReference(u)
		}

		// Skip non-HTTP protocols
		if u.Scheme != "http" && u.Scheme != "https" {
			continue
		}

		// Fetch and inline
		dataURI, err := fetchAsset(ctx, u.String())
		if err != nil {
			continue // Skip failed assets
		}

		img.MustEval("(dataURI) => this.src = dataURI", dataURI)
		fetched++
	}
	return fetched, nil
}

// embedCSS finds all link[rel="stylesheet"] elements and replaces their href with data URIs
func embedCSS(ctx context.Context, page *rod.Page, baseURL *url.URL, fetchedSoFar int) (int, error) {
	links := page.MustElements(`link[rel="stylesheet"]`)
	fmt.Printf("Found %d link[rel=stylesheet] elements\n", len(links))
	fetched := 0
	for _, link := range links {
		if fetchedSoFar+fetched >= MaxAssetsPerPage {
			break
		}

		href, err := link.Attribute("href")
		if err != nil || href == nil {
			continue
		}

		// Skip data URIs
		if strings.HasPrefix(*href, "data:") {
			continue
		}

		// Resolve relative URL
		u, err := url.Parse(*href)
		if err != nil {
			continue
		}
		if !u.IsAbs() {
			u = baseURL.ResolveReference(u)
		}

		// Skip non-HTTP protocols
		if u.Scheme != "http" && u.Scheme != "https" {
			continue
		}

		// Fetch and inline
		dataURI, err := fetchAsset(ctx, u.String())
		if err != nil {
			continue
		}

		link.MustEval("(dataURI) => this.href = dataURI", dataURI)
		fetched++
	}
	return fetched, nil
}

// embedScripts finds all script[src] elements and replaces their src with data URIs
func embedScripts(ctx context.Context, page *rod.Page, baseURL *url.URL, fetchedSoFar int) (int, error) {
	scripts := page.MustElements("script[src]")
	fmt.Printf("Found %d script[src] elements\n", len(scripts))
	fetched := 0
	for _, script := range scripts {
		if fetchedSoFar+fetched >= MaxAssetsPerPage {
			break
		}

		src, err := script.Attribute("src")
		if err != nil || src == nil {
			continue
		}

		// Skip data URIs
		if strings.HasPrefix(*src, "data:") {
			continue
		}

		// Resolve relative URL
		u, err := url.Parse(*src)
		if err != nil {
			continue
		}
		if !u.IsAbs() {
			u = baseURL.ResolveReference(u)
		}

		// Skip non-HTTP protocols
		if u.Scheme != "http" && u.Scheme != "https" {
			continue
		}

		// Fetch and inline
		dataURI, err := fetchAsset(ctx, u.String())
		if err != nil {
			continue
		}

		script.MustEval("(dataURI) => this.src = dataURI", dataURI)
		fetched++
	}
	return fetched, nil
}

// sanitizeFilename converts URL to a filesystem-safe filename
func sanitizeFilename(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "unknown"
	}

	// Return hostname + path, replacing invalid filesystem characters with underscores
	replacer := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		":", "_",
		"*", "_",
		"?", "_",
		"\"", "_",
		"<", "_",
		">", "_",
		"|", "_",
	)
	result := replacer.Replace(u.Hostname() + u.Path)

	// Limit filename length to avoid OS limits (take first 64 chars)
	if len(result) > 64 {
		result = result[:64]
	}

	return result
}

func fetchAsset(ctx context.Context, assetURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", assetURL, nil)
	if err != nil {
		return "", err
	}

	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to fetch asset: %s", resp.Status)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	// Determine content type
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}

	// Return base64 encoded with appropriate data URI prefix
	b64 := base64.StdEncoding.EncodeToString(data)
	return fmt.Sprintf("data:%s;base64,%s", contentType, b64), nil
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0644)
}
