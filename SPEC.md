# Archiver System Specification

## System Overview

The archiver implements a four-tier concurrent web crawling system built on Go channel-based coordination and the Rod browser automation library.

**Note on terminology:** "Job Manager" refers to the per-job coordinator (Tier 2). The global database writer (Tier 4) is called "Database Manager" to distinguish it from per-job managers.

### Tier 1: HTTP Frontend & User Interface

#### HTTP Request Handling
- Handles all HTTP requests job submission, status queries, and archive browsing (whether it's the user requesting a page, or HTMX requesting a dynamic update)
- Renders views using Go templates + semantic classless HTML5 + HTMX for dynamic updates + PicoCSS for styling
- Uses HATEOAS responding with pure HTML, in the classic HTMX style, for all endpoints --- no JSON!

#### Job Submission
- Validates `StartURL` format before accepting jobs and pings the URL to make sure it's reachable
- Builds a `Job` in memory for the user's request based on the submitted form
- Publishes the job to `newJobs chan Job` (defers persistence to Tier 4)
- Non-blocking: redirects immediately after job submission

#### Database Queries
- Queries database for UI rendering (job lists, status pages, search)

#### File Serving
- Serves archived HTML files directly from filesystem

### Tier 2: Job Manager (Per-Job)

#### Job Lifecycle & Coordination
- One goroutine per crawl job (new job or resumed from crash)
- Publishes a job update that marks the job as going from pending to processing as soon as it's started
- Manages per-job state: `urlQueue` (`chan`, buffered BFS frontier), `visited` URLs (`sync.Map`)
- Coordinates crawl depth tracking and enforces depth limits
- Launches fetch crawlers for each URL and aggregates results

#### Communication & State Management
- Receives new URLs via `urlQueue` channel from fetch crawlers (tier 3)
- Computes depth for discovered URLs and adds to queue if within limits
- Tracks visited URLs to prevent duplicate processing
- Publishes minimal metadata (no content blobs) to `jobUpdates`

#### Database & Concurrency
- **No database access** - publishes all state changes to Tier 4 via `jobUpdates` channel
- All persistence deferred to Database Manager for consistency

### Tier 3: Fetch Crawlers

#### Fetch & Archive Operations
- One goroutine per URL fetch operation (true parallelism)
- **Filesystem-first**: checks `{data_dir}/archiver/{domain}/{subdomain}/{path}/{file}.html` before network fetch
- If archive exists: reads content from disk, extracts links (no network request)
- If no archive: fetches via Rod, writes to domain-based hierarchy (`{domain}/{subdomain}/{path}/{file}.html`)
- Acquires Rod pages from global shared pool (`MaxRodPagePool` concurrent pages)
- **Independent file I/O**: each fetcher writes directly to disk (concurrent, no bottleneck)

#### Link Discovery & Filtering
- Extracts all links from page content (archived or freshly fetched)
- Filters links by domain (per `ArchiveOptions.DomainFilter`) before returning
- Filters by file extension (per `ArchiveOptions.FileTypes`) to respect user preferences
- Returns `CrawlResult` with discovered URLs (no content) to Tier 2

#### Error Isolation & Resource Management
- Isolated error handling: fetch failures don't crash job manager or other fetches
- Always releases Rod page back to pool via `defer pagePool.Put(page)`
- **No database access** - pure fetch/archive operation

### Tier 4: Database Manager (Global Coordinator)

#### Job Lifecycle Management
- Single goroutine that manages entire job lifecycle and persistence
- Select:
  - **Consumes from `newJobs chan Job`** - receives new jobs from Tier 1
  - **Consumes from `jobUpdates chan JobUpdate`** - receives crawl updates from Tier 2

#### Database Operations (sole writer)
- **Creates jobs**: INSERTs new job records (state: pending)
- **Updates state**: persists progress counters, URL statuses, and completion signals
- **Handles resumption**: on startup only, queries DB for `JobStateProcessing` jobs and spawns managers; runtime errors are shown in UI and require manual restart (idempotency guarantees allow safe retries)
- Enforces idempotency via unique constraints (composite index on job_id + url)

#### Spawning & Coordination
- **Spawns job managers**: launches `go runJobManager(job)` after successful DB insert or resumption
- **Sole database writer** - enforces consistency via single-writer pattern, no concurrent DB writes
- Channels all persistence through this single goroutine for predictable behavior

## Database Update Responsibilities by Tier

## Single Source of Truth & Database Access Pattern

**Authority Hierarchy:**
- **Database is source of truth** for job state, progress, and URL status
- **Filesystem is source of truth** for archived content (HTML files)
- **In-memory channels/sync.Map** are transient coordination mechanisms only

**Database Access Pattern:**
- Each tier's database responsibilities are documented in their descriptions above
- For detailed breakdown of CREATE/READ/UPDATE operations, see "Database Operations by Tier" below

## Core Types

```go
type JobState int

const (
    JobStatePending JobState = iota
    JobStateProcessing
    JobStateDone
    JobStateFailed
)

type DomainFilter int

const (
    FilterSameDomain DomainFilter = iota // Only follow links on exactly the same domain
    FilterSameDomainSubdomain // Follow links on the same domain and its subdomains
    FilterSameDomainSubdomainSubdir // Follow links on the same domain/subdomain and within the same subdirectory path
)

type ArchiveOptions struct {
    CrawlDepth   int
    DomainFilter DomainFilter
    FileTypes    []string
    ReaderMode   bool
}

type Job struct {
    ID           string
    StartURL     *url.URL
    MaxDepth     int
    State        JobState
    Progress     JobProgress
    Options      ArchiveOptions
    CreatedAt    time.Time
    UpdatedAt    time.Time
}

type JobProgress struct {
    TotalURLs    int
    ProcessedURLs int
    FailedURLs   int
}

type URLFailure struct {
    JobID        string
    URL          *url.URL
    ErrorMessage string
}

type JobUpdate struct {
    JobID        string
    URL          *url.URL
    ProgressUpdate *JobProgress // Nil if not updating progress
    Failure        *URLFailure  // Nil if URL succeeded (do not log to failure table if nil)
    DiscoveredURLs int          // Count of URLs found during this fetch (not full list to reduce channel memory pressure)
}

type CrawlResult struct {
    Links        []*url.URL
    Error        error
}
```

## Configuration Constants

```go
MaxURLQueueSize   = 1000  // Per-job URL queue buffer
MaxRodPagePool    = 3     // Global concurrent browser pages
MaxDBUpdates      = 1000  // Global jobUpdates channel buffer
MaxURLLength      = 2048  // URL validation limit
```

## State Machine

**Job States:**
- `JobStatePending` → `JobStateProcessing` → `JobStateDone`
- `JobStateProcessing` → `JobStateFailed` (terminal, no retry)

**URL Processing (In-Memory Only):**
- `pending` → `processing` → `done` (tracked via in-memory sync.Map)
- Failures logged to URL Failure Log table for user visibility
- Retry logic handled by job manager as needed

## Channel Architecture

**Global Channels (initialized at main):**
- `newJobs chan Job` - Tier 1 publishes new jobs here; Database Manager subscribes
- `jobUpdates chan JobUpdate` - Tier 2 publishes crawl updates here; Database Manager subscribes

**Per-Job Channels (created by job manager):**
- `urlQueue chan *url.URL` - BFS crawl frontier, limits in-flight URLs

## Resource Management

**Global Resources:**
- `*rod.Browser` - Single browser instance
- `*rod.PagePool` - Shared across all jobs (`MaxRodPagePool` pages)

**Per-Job Resources:**
- `sync.Map` - Thread-safe visited URL tracking (no mutexes)
- `urlQueue` - Buffered channel for BFS coordination

**Acquisition Pattern:**
- Fetch crawlers: `page := pagePool.Get(ctx)` (blocks if pool exhausted)
- Always released via `defer pagePool.Put(page)`

## Concurrency Guarantees

- **No mutexes:** All synchronization via channels and `sync.Map`
- **Error isolation:** Per-URL fetch failures don't crash spider or job
- **Natural backpressure:** `urlQueue` depth + Rod page pool limits concurrent work
- **Graceful shutdown:** Spiders drain `urlQueue` before exiting; in-flight fetches complete

## Database Persistence

**Job Table:**
- `id`, `start_url`, `max_depth`, `state`, `created_at`, `updated_at`
- `options` (JSON blob for ArchiveOptions)
- `progress_total`, `progress_processed`, `progress_failed`

**URL Failure Log Table:**
- `job_id`, `url`, `error_message`
- Simple append-only log of URLs that failed to archive
- Enables users to see what they were unable to archive
- No idempotency constraints (failures can be logged multiple times safely)

**Archive Storage:**
- Files stored on disk at `{data_dir}/archiver/{domain}/{subdomain}/{path}/{file}.html`
  - Example: `www.example.com/foo/bar.html` → `example.com/www/foo/bar.html`
  - Example: `old.reddit.com/r/foo/comments/post` → `reddit.com/old/r/foo/comments/post.html`
- Metadata stored in job table only
