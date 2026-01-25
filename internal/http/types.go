package http

import "archiver/internal/types"

// JobListContext - template context for /jobs listing page
type JobListContext struct {
	Jobs        []types.Job
	ActiveState string // current filter: "", "pending", "processing", "done", "failed"
}

// JobStatusContext - template context for individual job status page
type JobStatusContext struct {
	Job      types.Job
	Failures []types.URLFailure
}

// ArchiveBrowseContext - template context for archive file browser
type ArchiveBrowseContext struct {
	Job        types.Job
	BrowsePath string
	Files      []string
}
