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

	"archiver/internal/types"
	"archiver/internal/utils"

	"github.com/go-rod/rod"
)

const (
	MaxAssetsPerPage = 20 // Limit assets to prevent hanging on heavy pages
)

// isDocumentType checks if a URL points to a downloadable document
func isDocumentType(u *url.URL) bool {
	docExts := []string{".pdf", ".doc", ".docx", ".txt", ".md", ".rtf", ".odt"}
	pathLower := strings.ToLower(u.Path)
	for _, ext := range docExts {
		if strings.HasSuffix(pathLower, ext) {
			return true
		}
	}
	return false
}

// PageFetch fetches a single page and returns its content along with discovered links
func PageFetch(ctx context.Context,
	browser *rod.Browser,
	targetURL *url.URL,
	outputDir string,
	options types.ArchiveOptions,
	currentDepth int,
) (string, []*url.URL, error) {
	// Store original URL for asset resolution
	originalURL := *targetURL

	// Transform reddit URLs to old.reddit.com for better content capture (before loading)
	if targetURL.Host == "www.reddit.com" || targetURL.Host == "reddit.com" {
		targetURL.Host = "old.reddit.com"
	}

	// Handle documents directly via HTTP download
	if isDocumentType(targetURL) {
		return downloadDocument(ctx, targetURL, outputDir)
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

	// Extract all anchor hrefs (before relativizing, so we return absolute URLs)
	links, err := extractLinks(page)
	if err != nil {
		return "", nil, fmt.Errorf("failed to extract links: %w", err)
	}

	// Relativize links to point to archived files
	if err := utils.RelativizeLinks(page, &originalURL, options, currentDepth); err != nil {
		return "", nil, fmt.Errorf("failed to relativize links: %w", err)
	}

	// Get HTML content after modifications
	html := page.MustElement("html").MustHTML()

	// Close page
	page.MustClose()

	// Write HTML to file
	archivePath := utils.GenerateArchivePath(targetURL)
	outputPath := filepath.Join(outputDir, archivePath)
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

// embedAssets is a generic function for fetching and embedding assets concurrently
func embedAssets(
	ctx context.Context,
	page *rod.Page,
	fetchedSoFar int,
	selector string,
	extractURLAndIndex func(*rod.Element, int) (*url.URL, int, error),
	applyDOMUpdate func(*rod.Element, string), // element, dataURI
	name string, // for logging
) (int, error) {
	elements := page.MustElements(selector)
	fmt.Printf("Found %d %s elements\n", len(elements), name)

	type fetchResult struct {
		index   int
		dataURI string
	}

	results := make(chan fetchResult, MaxAssetsPerPage)

	// Check if we've already hit the limit
	if fetchedSoFar >= MaxAssetsPerPage {
		return 0, nil
	}

	// Extract and validate URLs in main loop, launch goroutines only for valid URLs
	processedCount := 0
	for i := 0; i < len(elements) && fetchedSoFar+processedCount < MaxAssetsPerPage; i++ {
		u, idx, err := extractURLAndIndex(elements[i], i)
		if err != nil || u == nil {
			continue
		}

		processedCount++
		go func(elementIdx int, assetURL string) {
			dataURI, err := fetchAsset(ctx, assetURL)
			if err != nil {
				return // Skip failed assets
			}
			results <- fetchResult{index: elementIdx, dataURI: dataURI}
		}(idx, u.String())
	}

	fetched := 0
	// Receive results serially and apply DOM updates
	for i := 0; i < processedCount; i++ {
		result := <-results
		applyDOMUpdate(elements[result.index], result.dataURI)
		fetched++
	}

	return fetched, nil
}

// embedImages finds all img elements and replaces their src with data URIs
func embedImages(ctx context.Context, page *rod.Page, baseURL *url.URL, fetchedSoFar int) (int, error) {
	return embedAssets(
		ctx,
		page,
		fetchedSoFar,
		"img[src]",
		func(el *rod.Element, idx int) (*url.URL, int, error) {
			src, err := el.Attribute("src")
			if err != nil || src == nil {
				return nil, 0, fmt.Errorf("no src")
			}

			// Skip data URIs
			if strings.HasPrefix(*src, "data:") {
				return nil, 0, fmt.Errorf("data URI")
			}

			// Resolve relative URL
			u, err := url.Parse(*src)
			if err != nil {
				return nil, 0, err
			}
			if !u.IsAbs() {
				u = baseURL.ResolveReference(u)
			}

			// Skip non-HTTP protocols
			if u.Scheme != "http" && u.Scheme != "https" {
				return nil, 0, fmt.Errorf("non-HTTP protocol")
			}

			return u, idx, nil
		},
		func(el *rod.Element, dataURI string) {
			el.MustEval("(dataURI) => this.src = dataURI", dataURI)
		},
		"img",
	)
}

// embedCSS finds all link[rel="stylesheet"] elements and replaces their href with data URIs
func embedCSS(ctx context.Context, page *rod.Page, baseURL *url.URL, fetchedSoFar int) (int, error) {
	return embedAssets(
		ctx,
		page,
		fetchedSoFar,
		`link[rel="stylesheet"]`,
		func(el *rod.Element, idx int) (*url.URL, int, error) {
			href, err := el.Attribute("href")
			if err != nil || href == nil {
				return nil, 0, fmt.Errorf("no href")
			}

			// Skip data URIs
			if strings.HasPrefix(*href, "data:") {
				return nil, 0, fmt.Errorf("data URI")
			}

			// Resolve relative URL
			u, err := url.Parse(*href)
			if err != nil {
				return nil, 0, err
			}
			if !u.IsAbs() {
				u = baseURL.ResolveReference(u)
			}

			// Skip non-HTTP protocols
			if u.Scheme != "http" && u.Scheme != "https" {
				return nil, 0, fmt.Errorf("non-HTTP protocol")
			}

			return u, idx, nil
		},
		func(el *rod.Element, dataURI string) {
			el.MustEval("(dataURI) => this.href = dataURI", dataURI)
		},
		"link[rel=stylesheet]",
	)
}

// embedScripts finds all script[src] elements and replaces their src with data URIs
func embedScripts(ctx context.Context, page *rod.Page, baseURL *url.URL, fetchedSoFar int) (int, error) {
	return embedAssets(
		ctx,
		page,
		fetchedSoFar,
		"script[src]",
		func(el *rod.Element, idx int) (*url.URL, int, error) {
			src, err := el.Attribute("src")
			if err != nil || src == nil {
				return nil, 0, fmt.Errorf("no src")
			}

			// Skip data URIs
			if strings.HasPrefix(*src, "data:") {
				return nil, 0, fmt.Errorf("data URI")
			}

			// Resolve relative URL
			u, err := url.Parse(*src)
			if err != nil {
				return nil, 0, err
			}
			if !u.IsAbs() {
				u = baseURL.ResolveReference(u)
			}

			// Skip non-HTTP protocols
			if u.Scheme != "http" && u.Scheme != "https" {
				return nil, 0, fmt.Errorf("non-HTTP protocol")
			}

			return u, idx, nil
		},
		func(el *rod.Element, dataURI string) {
			el.MustEval("(dataURI) => this.src = dataURI", dataURI)
		},
		"script[src]",
	)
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
	// Create parent directories if they don't exist
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// downloadDocument downloads a document (PDF, DOC, etc.) directly via HTTP
func downloadDocument(ctx context.Context, targetURL *url.URL, outputDir string) (string, []*url.URL, error) {
	// Create request with context
	req, err := http.NewRequestWithContext(ctx, "GET", targetURL.String(), nil)
	if err != nil {
		return "", nil, fmt.Errorf("failed to create request: %w", err)
	}

	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("failed to download document: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("failed to fetch document: %s", resp.Status)
	}

	// Read document content
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, fmt.Errorf("failed to read document: %w", err)
	}

	// Determine file extension
	ext := filepath.Ext(targetURL.Path)
	if ext == "" {
		// Try to get from Content-Type
		contentType := resp.Header.Get("Content-Type")
		switch {
		case strings.Contains(contentType, "pdf"):
			ext = ".pdf"
		case strings.Contains(contentType, "msword") || strings.Contains(contentType, "word"):
			ext = ".doc"
		default:
			ext = ".bin"
		}
	}

	// Generate output path
	archivePath := utils.GenerateArchivePath(targetURL)
	// Adjust extension if needed
	if !strings.HasSuffix(archivePath, ext) {
		archivePath = strings.TrimSuffix(archivePath, filepath.Ext(archivePath)) + ext
	}
	outputPath := filepath.Join(outputDir, archivePath)

	// Write file
	if err := os.WriteFile(outputPath, data, 0o644); err != nil {
		return "", nil, fmt.Errorf("failed to write document: %w", err)
	}

	// Documents don't contain links to follow
	return "", nil, nil
}
