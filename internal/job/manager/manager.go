package manager

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"

	"archiver/internal/fetcher"
	"archiver/internal/types"
	"archiver/internal/utils"
)

type urlWithDepth struct {
	URL   *url.URL
	Depth int
}

// RunJobManager manages a single crawl job - coordinates fetch workers, tracks visited URLs,
// enforces depth limits, and publishes updates to the Database Manager via jobUpdates channel
func RunJobManager(job types.Job, jobUpdates chan<- types.JobUpdate, browser *rod.Browser, outputDir string) {
	// Initialize per-job resources
	urlQueue := make(chan urlWithDepth, types.MaxURLQueueSize)
	visited := &sync.Map{}
	var (
		wg          sync.WaitGroup
		hasFailures atomic.Bool
	)

	// Publish initial state change: pending -> processing
	jobUpdates <- types.JobUpdate{
		JobID: job.ID,
		URL:   job.StartURL,
	}

	// Seed queue with start URL at depth 0
	urlQueue <- urlWithDepth{URL: job.StartURL, Depth: 0}

	// Shutdown watcher: waits for all workers to finish and queue to be empty, then closes queue
	go func() {
		for {
			wg.Wait()
			if len(urlQueue) == 0 {
				close(urlQueue)
				break
			}
		}
	}()

	// Main loop: launch workers for URLs from queue
	for u := range urlQueue {
		wg.Add(1)
		go func(u urlWithDepth) {
			defer wg.Done()
			// Check if URL already visited to prevent duplicate processing
			urlStr := u.URL.String()
			if _, alreadyVisited := visited.LoadOrStore(urlStr, true); alreadyVisited {
				return
			}

			// Fetch and archive the page
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, links, err := fetcher.PageFetch(ctx, browser, u.URL, outputDir, job.Options, u.Depth)

			if err != nil {
				hasFailures.Store(true)
				// Publish failure to jobUpdates
				jobUpdates <- types.JobUpdate{
					JobID: job.ID,
					URL:   u.URL,
					Failure: &types.URLFailure{
						JobID:        job.ID,
						URL:          u.URL,
						ErrorMessage: err.Error(),
					},
				}
				return
			}

			// Publish fetch success with discovered URL count
			jobUpdates <- types.JobUpdate{
				JobID:          job.ID,
				URL:            u.URL,
				DiscoveredURLs: len(links),
			}

			// Process discovered links
			nextDepth := u.Depth + 1
			for _, link := range links {
				// Filter by domain and subdirectory rules
				if !utils.ShouldArchiveURL(job.StartURL, link, job.Options, nextDepth) {
					continue
				}

				fmt.Printf("DEBUG: Queueing %s at depth %d\n", link.String(), nextDepth)
				// Enqueue filtered URL with incremented depth
				urlQueue <- urlWithDepth{
					URL:   link,
					Depth: nextDepth,
				}
			}
		}(u)
	}

	// Send final job status
	finalState := types.JobStateDone
	if hasFailures.Load() {
		finalState = types.JobStateFailed
	}
	fmt.Printf("Sending final job update: %i", finalState)
	jobUpdates <- types.JobUpdate{
		JobID: job.ID,
		State: finalState,
	}
}
