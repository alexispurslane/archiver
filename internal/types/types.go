package types

import (
	"net/url"
	"time"
)

type JobState int

const (
	JobStatePending JobState = iota
	JobStateProcessing
	JobStateDone
	JobStateFailed
)

type DomainFilter int

const (
	FilterSameDomain                DomainFilter = iota // Allow anything on the same domain (e.g., example.com can crawl the entire domain)
	FilterSameDomainSubdomain                           // Allow anything on the same subdomain.domain (e.g., www.example.com can only stay under www.example.com)
	FilterSameDomainSubdomainSubdir                     // Allow anything on the same subdomain.domain/subdir (e.g., www.example.com/blog can only stay under /blog)
)

type ArchiveOptions struct {
	CrawlDepth   int
	DomainFilter DomainFilter
	FileTypes    []string
	ReaderMode   bool
}

type JobProgress struct {
	TotalURLs     int
	ProcessedURLs int
	FailedURLs    int
}

type URLFailure struct {
	JobID        string
	URL          *url.URL
	ErrorMessage string
}

type Job struct {
	ID        string
	StartURL  *url.URL
	MaxDepth  int
	State     JobState
	Progress  JobProgress
	Options   ArchiveOptions
	CreatedAt time.Time
	UpdatedAt time.Time
}

type JobUpdate struct {
	JobID          string
	URL            *url.URL
	ProgressUpdate *JobProgress // Nil if not updating progress
	Failure        *URLFailure  // Nil if URL succeeded (do not log to failure table if nil)
	DiscoveredURLs int          // Count of URLs found during this fetch (not full list to reduce channel memory pressure)
	State          JobState     // Optional: final job completion state (Done/Failed), zero/pending otherwise
}

type CrawlResult struct {
	Links []*url.URL
	Error error
}

const (
	MaxURLQueueSize = 1000 // Per-job URL queue buffer
	MaxRodPagePool  = 3    // Global concurrent browser pages
	MaxDBUpdates    = 1000 // Global jobUpdates channel buffer
	MaxURLLength    = 2048 // URL validation limit
)
