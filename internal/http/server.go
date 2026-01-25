package http

import (
	"archiver/internal/db"
	"archiver/internal/types"
	"context"
	"database/sql"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Server - HTTP frontend server instance
type Server struct {
	db            *sql.DB // TODO: will need proper DB interface
	newJobs       chan types.Job
	templates     map[string]*template.Template
	dataDir       string
	archivePrefix string // URL prefix for archive files: "/archive"
}

// NewServer creates a new HTTP server instance
func NewServer(db *sql.DB, newJobs chan types.Job, dataDir, templatesDir string) (*Server, error) {
	layoutsDir := path.Join(templatesDir, "layouts")
	partialsDir := path.Join(templatesDir, "partials")
	pagesDir := path.Join(templatesDir, "pages")

	baseTmpl, err := template.ParseGlob(filepath.Join(layoutsDir, "*.html"))
	if err != nil {
		return nil, err
	}

	baseTmpl, err = baseTmpl.ParseGlob(filepath.Join(partialsDir, "*.html"))
	if err != nil {
		return nil, err
	}

	templates := make(map[string]*template.Template)
	err = filepath.Walk(pagesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if !info.IsDir() && filepath.Ext(path) == ".html" {
			pageTmpl, err := baseTmpl.Clone()
			if err != nil {
				return nil
			}

			pageTmpl, err = pageTmpl.ParseFiles(path)
			if err != nil {
				return err
			}

			templates[info.Name()] = pageTmpl
		}

		return nil
	})

	return &Server{
		db:            db,
		newJobs:       newJobs,
		dataDir:       dataDir,
		templates:     templates,
		archivePrefix: "/archive",
	}, nil
}

// RegisterRoutes sets up HTTP routes on the given mux
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	// Job-related routes
	mux.HandleFunc("GET /", s.handleHome)
	mux.HandleFunc("GET /jobs", s.handleJobList)
	mux.HandleFunc("GET /jobs/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/jobs", http.StatusMovedPermanently)
	})
	mux.HandleFunc("POST /jobs", s.handleJobSubmit)
	mux.HandleFunc("GET /jobs/{id}", s.handleJobStatus)

	// Archive file serving
	mux.HandleFunc("GET /archive/{id}/{path...}", s.handleArchiveBrowse)
}

// handleHome renders the homepage with job submission form
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	if err := s.templates["home.html"].Execute(w, nil); err != nil {
		http.Error(w, fmt.Sprintf("Template error: %v", err), http.StatusInternalServerError)
	}
}

// handleJobSubmit processes job submission form, validates URL, and publishes to queue
func (s *Server) handleJobSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse form values
	startURLStr := r.FormValue("url")
	if startURLStr == "" {
		http.Error(w, "URL is required", http.StatusBadRequest)
		return
	}

	crawlDepth, err := strconv.Atoi(r.FormValue("depth"))
	if err != nil || crawlDepth < 1 || crawlDepth > 10 {
		crawlDepth = 1 // default
	}

	domainFilterStr := r.FormValue("domain_filter")
	var domainFilter types.DomainFilter
	switch domainFilterStr {
	case "same-domain":
		domainFilter = types.FilterSameDomain
	case "subdir":
		domainFilter = types.FilterSameDomainSubdomainSubdir
	default:
		domainFilter = types.FilterSameDomainSubdomain
	}

	fileTypesStr := r.FormValue("file_types")
	if fileTypesStr == "" {
		fileTypesStr = "html,htm"
	}
	fileTypes := strings.Split(fileTypesStr, ",")
	for i, ft := range fileTypes {
		fileTypes[i] = strings.TrimSpace(ft)
	}

	readerMode := r.FormValue("reader_mode") == "on"

	// Validate URL format
	startURL, err := url.Parse(startURLStr)
	if err != nil || startURL.Scheme == "" || startURL.Host == "" {
		http.Error(w, "Invalid URL format", http.StatusBadRequest)
		return
	}

	// Ping URL to verify reachability
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Head(startURLStr)
	if err != nil {
		http.Error(w, fmt.Sprintf("URL unreachable: %v", err), http.StatusBadRequest)
		return
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		http.Error(w, fmt.Sprintf("URL returned error status: %d", resp.StatusCode), http.StatusBadRequest)
		return
	}

	// Build job
	jobID := fmt.Sprintf("job-%d", time.Now().Unix())
	job := types.Job{
		ID:       jobID,
		StartURL: startURL,
		MaxDepth: crawlDepth,
		State:    types.JobStatePending,
		Progress: types.JobProgress{},
		Options: types.ArchiveOptions{
			CrawlDepth:   crawlDepth,
			DomainFilter: domainFilter,
			FileTypes:    fileTypes,
			ReaderMode:   readerMode,
		},
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	// Publish to queue (non-blocking with timeout)
	select {
	case s.newJobs <- job:
		// Job accepted, redirect to status page
		http.Redirect(w, r, "/jobs/"+jobID, http.StatusSeeOther)
	default:
		http.Error(w, "System busy, please try again", http.StatusServiceUnavailable)
		return
	}
}

// handleJobList∏ renders the job listing page with optional state filter
func (s *Server) handleJobList(w http.ResponseWriter, r *http.Request) {
	stateFilter := r.URL.Query().Get("state")

	// Query database for jobs
	databaseCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	jobs, err := db.QueryJobs(databaseCtx, s.db, stateFilter)
	if err != nil {
		http.Error(w, fmt.Sprintf("Database error: %v", err), http.StatusInternalServerError)
		return
	}

	ctx := JobListContext{
		Jobs:        jobs,
		ActiveState: stateFilter,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// Check if this is an HTMX request - render partial template if so
	templateName := "base.html"
	if r.Header.Get("HX-Request") != "" {
		templateName = "jobs_table.html"
	}

	if err := s.templates.ExecuteTemplate(w, templateName, ctx); err != nil {
		http.Error(w, fmt.Sprintf("Template error: %v", err), http.StatusInternalServerError)
	}
}

// handleJobStatus renders individual job status page
func (s *Server) handleJobStatus(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")

	// Query database for job
	databaseCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	job, err := db.GetJob(databaseCtx, s.db, jobID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Database error: %v", err), http.StatusInternalServerError)
		return
	}

	if job == nil {
		http.NotFound(w, r)
		return
	}

	// Query failures for this job
	failures, err := db.GetJobFailures(databaseCtx, s.db, jobID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Database error: %v", err), http.StatusInternalServerError)
		return
	}

	ctx := JobStatusContext{
		Job:      *job,
		Failures: failures,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "base.html", ctx); err != nil {
		http.Error(w, fmt.Sprintf("Template error: %v", err), http.StatusInternalServerError)
	}
}

// handleArchiveBrowse serves archived files or directory listings
func (s *Server) handleArchiveBrowse(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	path := r.PathValue("path")

	// TODO: serve files from filesystem or render directory listing
	// For now, render empty directory listing
	ctx := ArchiveBrowseContext{
		Job: types.Job{
			ID:       jobID,
			StartURL: &url.URL{Scheme: "https", Host: "example.com"},
			State:    types.JobStateDone,
		},
		BrowsePath: path,
		Files:      []string{}, // Empty for now
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates["archive_browse.html"].Execute(w, ctx); err != nil {
		http.Error(w, fmt.Sprintf("Template error: %v", err), http.StatusInternalServerError)
	}
}
