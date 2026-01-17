 **URL Archiver System - Technical Specification Report**

---

## 1. Project Overview

A self-hosted web application for archiving URLs with optional recursive crawling, built in Go with HTMX frontend. Uses Playwright to render modern web pages (SPAs, JavaScript-heavy sites) and stores archives as static files with rewritten relative paths for offline viewing.

**Core Features:**
- Queue-based asynchronous archiving system
- Configurable concurrent worker pool
- Recursive crawling with domain/subdomain/subdirectory filtering
- Per-job file type filtering (HTML, PDF, CSS, images, JS)
- Reader mode support (stores both versions)
- Authentication + IP whitelisting
- Persistent SQLite-backed job queue with progress tracking
- Responsive HTMX+semantic HTML+PicoCSS UI

---

## 2. Technology Stack

**Backend:**
- **Go 1.26**: Primary language (concurrent workers, channel architecture)
- **Chi Router**: Lightweight HTTP routing
- **modernc.org/sqlite**: Pure Go SQLite driver (no CGO, single binary)
- **playwright-go**: Headless browser automation

**Frontend:**
- **Go HTML Templates**: Server-side rendering
- **HTMX**: Dynamic UI updates without SPA complexity
- **PicoCSS**: Classless CSS framework (responsive, semantic HTML)
- **Server-Sent Events**: Live progress updates (fallback to polling)

**Storage:**
- **SQLite**: Job queue, metadata, configuration
- **Filesystem**: Archived content (static HTML/resources)

---

## 3. System Architecture

### 3.1 Component Diagram

```
┌─────────────────────────────────────────────────────────────┐
│                        Web Interface                         │
│  (Go Templates + HTMX + PicoCSS)                           │
└──────────────────────┬──────────────────────────────────────┘
                       │
┌──────────────────────▼──────────────────────────────────────┐
│                    HTTP Server                               │
│  • Auth Middleware (Basic Auth + IP Whitelist)            │
│  • Queue Handler (POST /queue)                            │
│  • Status Handler (GET /jobs)                             │
│  • Settings Handler (POST /settings)                      │
│  • Archive Viewer (Static file server)                    │
└──────────────────────┬──────────────────────────────────────┘
                       │
┌──────────────────────▼──────────────────────────────────────┐
│                  Job Manager Goroutine                      │
│  • newJobs chan (UI → Manager)                            │
│  • jobUpdates chan (Workers → Manager)                    │
│  • jobOutput chan (Manager → Workers)                     │
│  • DB seeding on startup                                  │
│  • Serializes all writes to SQLite                        │
└──────────────────────┬──────────────────────────────────────┘
                       │
        ┌──────────────┼──────────────┐
        │              │              │
┌───────▼──────┐ ┌───▼──────┐ ┌────▼──────┐
│ Worker 1     │ │ Worker 2 │ │ Worker N  │
│              │ │          │ │           │
│ Playwright   │ │Browser   │ │Browser    │
│ Browser      │ │Instance  │ │Instance   │
│ Instance     │ │          │ │           │
└───────┬──────┘ └───┬──────┘ └────┬──────┘
        │            │             │
        └────────────┴─────────────┘
                       │
┌──────────────────────▼──────────────────────────────────────────────────────────┐
│                   Archive Storage                                                │
│  data/archives/{domain}_YYYYMMDD_HHMMSS/                                         │
│  • index.html (rewritten relative paths)                                         │
│  • other-files.html (rewritten relative paths)                                   │
│  • subdomain/... (recursively has this same structure, rewritten relative paths) │
│  • resources/ (CSS, JS, images)                                                  │
│  • reader_mode/ (optional reader version)                                        │
└──────────────────────────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────┐
│       SQLite DB                data/archiver.db             │
│                                                             │
│  jobs table:         │  settings table:                     │
│  • id, url, status   │  • max_workers                       │
│  • crawl_options     │  • other runtime settings            │
│  • progress_pct      │                                      │
│  • created_at        │                                      │
└──────────────────────┴──────────────────────────────────────┘
```

### 3.2 Channel Communication Flow

**Channel Types:**
```go
// Job submission from UI
newJobs chan Job

// Job distribution to workers
jobOutput chan Job

// Multi-sender (workers) → single receiver (manager)
jobUpdates chan JobUpdate

// Type definitions
type Job struct {
    ID              int
    URL             string
    Status          string // pending, processing, done, failed
    ProgressPct     int
    Options         ArchiveOptions
    CreatedAt       time.Time
    StartedAt       *time.Time
    CompletedAt     *time.Time
    Error           string
}

type ArchiveOptions struct {
    CrawlDepth        int      // 0=single page, 1+=recursive
    DomainFilter      string   // same_domain, same_domain_subdomain, same_domain_subdomain_subdir
    FileTypes         []string // "html", "pdf", "css", "images", "js"
    ReaderMode        bool     // store both versions
}

type JobUpdate struct {
    JobID        int
    Status       string // processing, done, failed
    ProgressPct  int    // 0-100
    CurrentFile  string // filename being processed
    Error        string
}
```

**Channel Buffer Sizes:**
- `newJobs`: 100 (UI submissions)
- `jobOutput`: Number of workers × 2 (prevents blocking)
- `jobUpdates`: 1000 (workers send frequent updates)

---

## 4. Database Schema

```sql
-- Jobs table (primary queue and archive history)
CREATE TABLE jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    url TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('pending', 'processing', 'done', 'failed')),
    progress_pct INTEGER DEFAULT 0,
    crawl_depth INTEGER NOT NULL,
    domain_filter TEXT NOT NULL,
    file_types TEXT NOT NULL, -- JSON array
    reader_mode BOOLEAN DEFAULT FALSE,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    started_at TIMESTAMP,
    completed_at TIMESTAMP,
    error TEXT,
    archive_path TEXT -- filesystem path to archive directory
);

-- Settings table (runtime configuration)
CREATE TABLE settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Indexes
CREATE INDEX idx_jobs_status ON jobs(status);
CREATE INDEX idx_jobs_created ON jobs(created_at DESC);

-- Initial settings
INSERT INTO settings (key, value) VALUES ('max_workers', '3');
```

---

## 5. Configuration Structure

**config.json** (loaded at startup):
```json
{
    "server": {
        "host": "0.0.0.0",
        "port": 8080,
        "auth": {
            "username": "admin",
            "password": "bcrypt_hash",
            "session_secret": "random_32_byte_string"
        },
        "ip_whitelist_enabled": true,
        "ip_whitelist": ["127.0.0.1", "192.168.1.0/24"]
    },
    "storage": {
        "data_dir": "./data",
        "db_path": "./data/archiver.db"
    },
    "archiver": {
        "default_max_workers": 3,
        "default_file_types": ["html", "css", "images", "js", "pdf"],
        "user_agent": "ArchiverBot/1.0 (+https://yourdomain.com)"
    }
}
```

**Runtime Settings** (in SQLite, user-configurable via UI):
- `max_workers`: Current worker pool size

---

## 6. Worker Pool Architecture

### 6.1 Job Manager Goroutine

**Responsibilities:**
1. **Startup**: Query DB for `pending` jobs, add to `jobOutput` channel
2. **New Jobs**: Listen on `newJobs` channel from UI, insert to DB, add to output channel
3. **Updates**: Listen on `jobUpdates` channel from workers, update DB
4. **Coordination**: Ensure only one goroutine writes to DB (prevents contention)

**Pseudocode:**
```go
func jobManager() {
    // Seed queue from DB on startup
    pendingJobs := queryPendingJobs()
    for _, job := range pendingJobs {
        jobOutput <- job
    }
    
    for {
        select {
        case job := <-newJobs:
            // Insert to DB
            jobID := insertJob(job)
            job.ID = jobID
            // Add to worker queue
            jobOutput <- job
            
        case update := <-jobUpdates:
            // Update job in DB
            updateJobInDB(update)
            
        case <-shutdown:
            return
        }
    }
}
```

### 6.2 Worker Goroutines

**Responsibilities:**
- Pull jobs from `jobOutput` channel
- Maintain persistent Playwright browser instance
- Archive content according to options
- Send progress updates via `jobUpdates` channel
- Perform URL rewriting for relative paths

**Worker Lifecycle:**
1. `go worker(id)` started for each worker in pool
2. Initialize browser: `browser := playwright.Launch()`
3. Loop:
   - `job := <-jobOutput`
   - Mark job as "processing"
   - Archive job
   - Mark as "done" or "failed"

### 6.3 Worker Pool Sizing

**Default**: 3 workers  
**Configurable**: Runtime via UI (updates `settings` table, sends signal to manager)

**Scaling Strategy:**
- Decrease: Don't start new jobs, wait for current jobs to complete, kill workers
- Increase: Start new `go worker()` goroutines

---

## 7. Core Archiver Algorithm

### 7.1 URL Filtering

```go
type DomainFilter int

const (
    FilterSameDomain DomainFilter = iota
    FilterSameDomainSubdomain
    FilterSameDomainSubdomainSubdir
)

func shouldArchive(url, jobURL string, filter DomainFilter) bool {
    switch filter {
    case FilterSameDomain:
        return getDomain(url) == getDomain(jobURL)
    case FilterSameDomainSubdomain:
        return getBaseDomain(url) == getBaseDomain(jobURL)
    case FilterSameDomainSubdomainSubdir:
        return strings.HasPrefix(url, getDirectory(jobURL))
    }
    return false
}
```

### 7.2 Recursive Crawling Algorithm



### 7.3 File Type Filtering

### 7.4 URL Rewriting for Relative Paths

**Goal**: Make archived HTML work when opened directly from filesystem

---

## 8. Archive Storage Structure

```
data/
├── archiver.db
└── archives/
    └── example.com_20240117_143022/
        ├── index.html              # Main page (rewritten URLs)
        ├── index_reader.html       # Reader mode version (if enabled)
        ├── resources/
        │   ├── css/
        │   │   └── styles.css
        │   ├── js/
        │   │   └── app.js
        │   └── images/
        │       └── logo.png
        └── about/
            └── index.html          # Subdirectory page
```

**Archive Directory Naming:**
- `{domain}_{timestamp}`
- Timestamp: `YYYYMMDD_HHMMSS` (24-hour format)
- Sanitized domain (replace `.` with `_`, strip special chars)

---

## 9. UI/UX Design

### 9.1 Page Structure

**Navigation:**
- `/` - Dashboard (queue new URL, view active jobs)
- `/jobs` - Job list (all jobs, with optional filters)
- `/archive/{id}` - View archived content
- `/settings` - Configure worker pool, server settings

## 10. Security Model

### 10.1 Authentication

1. Basic Auth + Sessions.
2. **Session Management:**
   - Store session tokens in SQLite (simple KV table)
   - 24-hour session lifetime
   - HTTP-only cookies

### 10.2 IP Whitelisting

- IP whitelisting can be turned on or off.
  - If off, then all IPs are allowed
  - If on, then only the whitelisted IPs are allowed

---

## 11. HTMX/HATEOAS Endpoints

Since we're using HTMX with HATEOAS principles, endpoints primarily return HTML with appropriate HTMX attributes, not raw JSON.

### 11.1 Full Page Endpoints (Return Complete HTML)

**GET /**
- Dashboard page with queue form and active jobs
- Returns: Full HTML page

**GET /jobs**
- Job list page (all jobs with filters/sorting)
- Returns: Full HTML page

**GET /settings**
- Settings page (worker pool, server config)
- Returns: Full HTML page

**GET /archive/{id}**  
- Archive content viewer with file browser
- Returns: Full HTML page

### 11.2 HTMX Fragment Endpoints (Return HTML Fragments)

**GET /htmx/jobs**
- Query params: `?status=pending,processing` (filter by status)
- Returns: `<tbody>` HTML fragment with job rows for HTMX swap
- HTMX Usage: `hx-get="/htmx/jobs" hx-trigger="every 2s" hx-target="#job-tbody"`

**GET /htmx/jobs/{id}**
- Returns: Single `<tr>` HTML row for one job (for targeted updates)
- HTMX Usage: `hx-get="/htmx/jobs/123" hx-trigger="load"`

**POST /htmx/queue**
- Form data: `url`, `crawl_depth`, `domain_filter`, `file_types[]`, `reader_mode`
- On success: Returns `<tr>` HTML of new job (appends to table)
- On error: Returns `<div class="error">...</div>` with validation errors
- HTMX Usage: `hx-post="/htmx/queue" hx-target="#job-tbody" hx-swap="afterbegin"`

**GET /htmx/queue-form**
- Returns: HTML fragment of queue form (for refreshing after errors)
- Used when form submission fails to re-render form with error states

**GET /htmx/settings-form**
- Returns: HTML fragment of settings form
- Used for live updates of worker count display

**POST /htmx/settings**
- Form data: Settings key-value pairs (e.g., `max_workers=5`)
- On success: Returns `<div class="success">Settings updated</div>` and updated settings display
- On error: Returns `<div class="error">...</div>` with validation errors
- HTMX Usage: `hx-post="/htmx/settings" hx-target="#settings-status" hx-swap="outerHTML"`

**GET /htmx/archive-browser/{id}/{path...}**
- Returns: HTML fragment of file/directory listing for archive browser
- HTMX Usage: `hx-get` for navigating archive structure without page reload

### 11.3 Server-Sent Events (Live Updates)

**GET /events/progress**
- Returns: `text/event-stream` with Server-Sent Events
- Event format:
```
event: job_update
data: {"job_id": 123, "status": "processing", "progress_pct": 45, "current_file": "styles.css"}

event: job_complete
data: {"job_id": 123, "status": "done", "archive_path": "example.com_20240117/"}
```
- HTMX Usage: `<div hx-ext="sse" sse-connect="/events/progress" sse-swap="job_update"></div>`

**GET /events/worker-status**
- Returns: SSE stream of worker pool status changes
- Used for live updating worker count display in settings

### 11.4 Static Assets

**GET /static/{path...}**
- Serves static files: CSS, JS, images
- Example: `/static/pico.min.css`, `/static/custom.css`

---

## 13. Error Handling & Resilience

### 13.1 Job Failure Scenarios

| Scenario | Handling |
|----------|----------|
| Playwright timeout | Mark job failed, capture error |
| Network error (DNS, 404) | Mark specific file failed, continue with others |
| Disk full | Graceful shutdown, mark job failed |
| Invalid URL | Reject on submission, show validation error |

### 13.2 Worker Recovery

```go
func worker(id int) {
    defer func() {
        if r := recover(); r != nil {
            log.Errorf("Worker %d panic: %v", id, r)
            // Restart worker after delay
            time.Sleep(5 * time.Second)
            go worker(id)
        }
    }()
    
    // Normal worker logic
}
```

### 13.3 Browser Crash Recovery

```go
func (w *Worker) ensureBrowser() {
    if w.browser == nil || w.browser.IsConnected() == false {
        log.Warn("Browser disconnected, restarting...")
        w.browser = w.launchBrowser()
    }
}
```

---

## 14. Deployment & Operations

### 14.1 Directory Structure

```
archiver/
├── cmd/server/main.go
├── internal/
│   ├── server/          # HTTP handlers, middleware
│   ├── archiver/        # Playwright crawling, URL rewriting
│   ├── queue/           # Job manager, workers
│   ├── storage/         # Filesystem operations
│   ├── db/              # SQLite queries, migrations
│   ├── config/          # Config loading
│   └── models/          # Types (Job, ArchiveOptions, etc.)
├── web/
│   ├── templates/       # Go HTML templates
│   └── static/          # PicoCSS, custom CSS
├── config.json
├── .env (optional)
├── go.mod
├── go.sum
└── README.md
```

### 14.2 Configuration Management

**Environment Variables (optional, override config.json):**
```bash
ARCHIVER_PORT=8080
ARCHIVER_AUTH_USERNAME=admin
ARCHIVER_AUTH_PASSWORD_HASH=$2a$10$...
ARCHIVER_DATA_DIR=/var/lib/archiver
ARCHIVER_IP_WHITELIST=127.0.0.1,192.168.1.0/24
```

**Config Loading Priority:**
1. CLI flags (highest priority)
2. Environment variables (override config.json)
3. config.json
4. Defaults (lowest priority)

### 14.3 Backup Strategy

**Critical Data:**
- SQLite DB: `data/archiver.db`
- Archives: `data/archives/`

**Recommended:**
```bash
# Cron job
0 2 * * * /usr/bin/sqlite3 /var/lib/archiver/data/archiver.db ".backup /backup/archiver_$(date +%Y%m%d).db"

# Or: Use Litestream for continuous replication
```

---

## 15. Development Guidelines

### 15.1 Code Style

- **Go**: Follow `gofmt`, `golint`, `go vet`
- **Templates**: Semantic HTML, ARIA attributes for accessibility
- **HTMX**: Progressive enhancement, no JS dependency for basic functionality

### 15.2 Testing Strategy

```go
// Unit tests
go test ./internal/archiver/... -cover
go test ./internal/queue/... -cover

// Integration tests
go test ./tests/integration/... 

// E2E tests (Playwright for Playwright!)
playwright test tests/e2e/
```

### 15.3 Build & Release

```bash
# Build single binary
CGO_ENABLED=0 go build -ldflags="-s -w" -o archiver cmd/server/main.go

# Cross-compile
GOOS=linux GOARCH=amd64 go build -o archiver-linux-amd64 cmd/server/main.go
GOOS=darwin GOARCH=amd64 go build -o archiver-darwin-amd64 cmd/server/main.go

# Docker (optional)
docker build -t archiver:latest .
```

---

## 16. Summary of Technical Decisions

| Decision     | Choice                          | Rationale                                                      |
|--------------|---------------------------------|----------------------------------------------------------------|
| **Language** | Go                              | Native concurrency, static binary, mature HTTP/Playwright libs |
| **Database** | SQLite (modernc.org/sqlite)     | Single binary, no external deps, ACID, simple queries          |
| **Frontend** | HTMX + PicoCSS                  | No build step, semantic HTML, progressive enhancement          |
| **Queue**    | Channel-based w/ DB persistence | Best of both worlds: async workers + crash recovery            |
| **Browser**  | Playwright (1 per worker)       | Renders SPAs, handles cookies/login, accurate snapshots        |
| **Workers**  | Configurable runtime            | User can tune based on hardware/RAM                            |
| **Auth**     | Basic Auth + Sessions           | Simple, no external auth providers, self-contained             |
| **Archives** | Filesystem (domain_timestamp)   | Static file server compatible, easy to backup/view             |
| **Progress** | Per-file updates                | Granular, accurate, users see real movement                    |
