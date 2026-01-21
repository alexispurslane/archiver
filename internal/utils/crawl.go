package utils

import (
	"archiver/internal/types"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/go-rod/rod"
)

// GetRootDomain extracts the root domain from a hostname
// e.g., "www.example.com" -> "example.com", "old.reddit.com" -> "reddit.com"
func GetRootDomain(hostname string) string {
	parts := strings.Split(hostname, ".")
	if len(parts) >= 2 {
		return strings.Join(parts[len(parts)-2:], ".")
	}
	return hostname
}

// ParseDomain extracts subdomains and root domain from hostname
// Returns subdomains (like ["old", "www"]), root domain (like "reddit.com")
func ParseDomain(hostname string) (subdomains []string, rootDomain string) {
	if hostname == "" {
		return nil, ""
	}

	parts := strings.Split(hostname, ".")

	// Handle cases like "example.com" (no subdomain)
	if len(parts) == 2 {
		return nil, hostname
	}

	// Handle cases like "www.example.com" or "old.reddit.com"
	if len(parts) >= 3 {
		// Subdomains are everything except the last 2 parts
		subdomains = parts[:len(parts)-2]
		// Root domain is the last 2 parts
		rootDomain = strings.Join(parts[len(parts)-2:], ".")
		return subdomains, rootDomain
	}

	return nil, hostname
}

// GenerateArchivePath creates a path following {domain}/{subdomain}/{path}/{file}.html structure
func GenerateArchivePath(u *url.URL) string {
	hostname := u.Hostname()
	pathPath := u.Path

	// Parse domain components
	subdomains, rootDomain := ParseDomain(hostname)
	if rootDomain == "" {
		rootDomain = "unknown"
	}

	// Build the path components:
	// [rootDomain] [subdomains...] [path segments...] [filename]
	pathComponents := []string{rootDomain}
	pathComponents = append(pathComponents, subdomains...)

	// Split and add path parts
	pathSegments := strings.Split(strings.Trim(pathPath, "/"), "/")
	for _, seg := range pathSegments {
		if seg != "" {
			pathComponents = append(pathComponents, seg)
		}
	}

	// If no path segments exist (URL was like "example.com/" or "example.com"), use "index"
	if len(pathSegments) == 0 || (len(pathSegments) == 1 && pathSegments[0] == "") {
		pathComponents = append(pathComponents, "index")
	}

	// Reconstruct full path - all segments including filename are already in pathComponents
	fullPath := filepath.Join(pathComponents...)

	// Ensure the final filename ends with .html
	if !strings.HasSuffix(fullPath, ".html") {
		fullPath = fullPath + ".html"
	}

	return fullPath
}

// isWebAssetType checks if a URL is a web asset that shouldn't be processed as HTML
func isWebAssetType(u *url.URL) bool {
	assetExts := []string{".jpg", ".jpeg", ".png", ".gif", ".svg", ".ico", ".css", ".js", ".woff", ".woff2", ".ttf", ".eot", ".webp", ".mp4", ".webm"}
	pathLower := strings.ToLower(u.Path)
	for _, ext := range assetExts {
		if strings.HasSuffix(pathLower, ext) {
			return true
		}
	}
	return false
}

// ShouldArchiveURL determines if a URL should be archived locally based on filters and depth
func ShouldArchiveURL(baseURL, targetURL *url.URL, options types.ArchiveOptions, currentDepth int) bool {
	// Check depth limit
	if currentDepth >= options.CrawlDepth || isWebAssetType(targetURL) {
		return false
	}

	// Check domain filter based on settings
	switch options.DomainFilter {
	case types.FilterSameDomain:
		// Only follow links on exactly the same domain
		return baseURL.Hostname() == targetURL.Hostname()

	case types.FilterSameDomainSubdomain:
		// Follow links on the same root domain (any subdomain)
		return GetRootDomain(baseURL.Hostname()) == GetRootDomain(targetURL.Hostname())

	case types.FilterSameDomainSubdomainSubdir:
		// Follow links on same root domain AND within same subdirectory path
		if GetRootDomain(baseURL.Hostname()) != GetRootDomain(targetURL.Hostname()) {
			return false
		}
		// Check if paths share the same subdirectory structure
		basePath := filepath.Dir(baseURL.Path)
		targetPath := filepath.Dir(targetURL.Path)
		return basePath == targetPath

	default:
		return false
	}
}

// relativizeLinks modifies anchor hrefs to point to archived files when applicable
func RelativizeLinks(page *rod.Page, pageURL *url.URL, options types.ArchiveOptions, currentDepth int) error {
	anchors := page.MustElements("a[href]")

	for _, anchor := range anchors {
		href, err := anchor.Attribute("href")
		if err != nil || href == nil {
			continue
		}

		// Parse the href as a URL
		u, err := url.Parse(*href)
		if err != nil {
			continue
		}

		// Skip fragment-only links (e.g., #section)
		if u.Fragment != "" && u.Scheme == "" && u.Host == "" && u.Path == "" {
			continue
		}

		// Convert relative URLs to absolute for processing
		if !u.IsAbs() {
			u = pageURL.ResolveReference(u)
		}

		// Check if this URL should be archived locally
		if ShouldArchiveURL(pageURL, u, options, currentDepth) {
			// Generate archive paths for both the current page and the target
			currentArchivePath := GenerateArchivePath(pageURL)
			targetArchivePath := GenerateArchivePath(u)

			// Compute relative path from current to target
			relPath, err := filepath.Rel(filepath.Dir(currentArchivePath), targetArchivePath)
			if err != nil {
				continue
			}

			// Update the href to point to the local file
			anchor.MustEval("(path) => this.href = path", relPath)
		}
	}

	return nil
}
