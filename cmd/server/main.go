package main

import (
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	"archiver/internal/job/manager"
	"archiver/internal/types"

	"github.com/go-rod/rod"
)

func main() {
	urlFlag := flag.String("url", "", "Start URL to crawl (required)")
	depthFlag := flag.Int("depth", 1, "Maximum crawl depth")
	domainFilterFlag := flag.String("domain-filter", "subdomain", "Domain filter: same-domain, subdomain, subdir")
	fileTypesFlag := flag.String("file-types", "html,htm", "Comma-separated file types to archive")
	readerModeFlag := flag.Bool("reader-mode", false, "Enable reader mode")
	outputDirFlag := flag.String("output", "", "Output directory (default: temp dir)")
	flag.Parse()

	if *urlFlag == "" {
		flag.Usage()
		log.Fatal("--url is required")
	}

	targetURL, err := url.Parse(*urlFlag)
	if err != nil {
		log.Fatalf("Invalid URL: %v", err)
	}

	// Parse domain filter
	var domainFilter types.DomainFilter
	switch strings.ToLower(*domainFilterFlag) {
	case "same-domain":
		domainFilter = types.FilterSameDomain
	case "subdomain":
		domainFilter = types.FilterSameDomainSubdomain
	case "subdir":
		domainFilter = types.FilterSameDomainSubdomainSubdir
	default:
		log.Fatalf("Invalid domain-filter: %s (must be same-domain, subdomain, or subdir)", *domainFilterFlag)
	}

	// Parse file types
	fileTypes := strings.Split(*fileTypesFlag, ",")
	for i, ft := range fileTypes {
		fileTypes[i] = strings.TrimSpace(ft)
	}

	// Setup output directory
	outputDir := *outputDirFlag
	if outputDir == "" {
		outputDir, err = os.MkdirTemp("", "archiver-*")
		if err != nil {
			log.Fatalf("Failed to create temp dir: %v", err)
		}
	} else {
		if err := os.MkdirAll(outputDir, 0755); err != nil {
			log.Fatalf("Failed to create output dir: %v", err)
		}
	}

	// Create browser instance
	browser := rod.New().MustConnect()
	defer browser.MustClose()

	// Create job
	jobID := fmt.Sprintf("job-%d", time.Now().Unix())
	job := types.Job{
		ID:       jobID,
		StartURL: targetURL,
		MaxDepth: *depthFlag,
		State:    types.JobStatePending,
		Progress: types.JobProgress{},
		Options: types.ArchiveOptions{
			CrawlDepth:   *depthFlag,
			DomainFilter: domainFilter,
			FileTypes:    fileTypes,
			ReaderMode:   *readerModeFlag,
		},
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	// Create job updates channel
	jobUpdates := make(chan types.JobUpdate, types.MaxDBUpdates)
	done := make(chan struct{})

	// Start job update listener
	go func() {
		for update := range jobUpdates {
			timestamp := time.Now().Format(time.RFC3339)

			if update.State != 0 {
				stateStr := "PENDING"
				switch update.State {
				case types.JobStateProcessing:
					stateStr = "PROCESSING"
				case types.JobStateDone:
					stateStr = "DONE"
				case types.JobStateFailed:
					stateStr = "FAILED"
				}
				log.Printf("[%s] Job %s state: %s", timestamp, job.ID, stateStr)
			}

			if update.Failure != nil {
				log.Printf("[%s] FAILURE: %s - %s", timestamp, update.Failure.URL.String(), update.Failure.ErrorMessage)
			} else if update.URL != nil && update.DiscoveredURLs > 0 {
				log.Printf("[%s] Fetched %s - discovered %d URLs", timestamp, update.URL.String(), update.DiscoveredURLs)
			} else if update.URL != nil {
				log.Printf("[%s] Fetched %s", timestamp, update.URL.String())
			}
		}
		close(done)
	}()

	log.Printf("Starting job %s: %s", job.ID, job.StartURL.String())
	log.Printf("Output directory: %s", outputDir)
	log.Printf("Options: depth=%d, filter=%v, types=%v, reader=%v",
		job.Options.CrawlDepth, job.Options.DomainFilter, job.Options.FileTypes, job.Options.ReaderMode)

	// Run job manager
	manager.RunJobManager(job, jobUpdates, browser, outputDir)

	// Close channel and wait for listener
	close(jobUpdates)
	<-done

	log.Println("Job completed")
}
