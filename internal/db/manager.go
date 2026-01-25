package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"time"

	"archiver/internal/types"

	_ "github.com/glebarez/go-sqlite"
)

// OpenDatabase creates and configures a SQLite database handle optimized for
// multiple concurrent readers and a single writer pattern.
func OpenDatabase(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Configure connection pooling for multiple concurrent readers.
	// SQLite WAL mode allows multiple readers to operate concurrently with one writer.
	// The single-writer pattern is enforced by having all writes go through this single
	// goroutine, NOT by limiting connections. We need multiple connections so concurrent
	// reader goroutines (in other parts of the system) can query the database without
	// blocking each other.
	db.SetMaxOpenConns(25)   // Allow multiple concurrent readers
	db.SetMaxIdleConns(5)    // Keep idle connections ready for bursts
	db.SetConnMaxLifetime(0) // Connections never expire

	// Enable WAL mode for better concurrency between readers and writer
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to enable WAL mode: %w", err)
	}

	return db, nil
}

// RunDatabaseManager is the single goroutine responsible for all database operations.
// It enforces the single-writer pattern for consistency and handles both new job creation
// and job update persistence.
func RunDatabaseManager(
	db *sql.DB,
	newJobs chan types.Job,
	jobUpdates chan types.JobUpdate,
	errorLogger func(error),
) (err error) {
	// Create internal context with timeouts for database operations
	dbCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Prepare statements for efficiency
	stmts, err := prepareStatements(dbCtx, db)
	if err != nil {
		return fmt.Errorf("failed to prepare statements: %w", err)
	}
	defer func() {
		if closeErr := stmts.close(); closeErr != nil {
			closeErr = fmt.Errorf("failed to close prepared statements: %w", closeErr)
			if err != nil {
				// If we already have an error, combine them
				err = fmt.Errorf("%v; %v", err, closeErr)
			} else {
				// Otherwise, set the error to the close error
				err = closeErr
			}
		}
	}()

	// Resume any jobs that were processing when the system crashed
	if err := resumeProcessingJobs(dbCtx, db, stmts, jobUpdates, errorLogger); err != nil {
		return fmt.Errorf("failed to resume processing jobs: %w", err)
	}

	// Main event loop
	for {
		select {
		case <-dbCtx.Done():
			return dbCtx.Err()

		case job := <-newJobs:
			// Create a timeout context for this write operation
			opCtx, opCancel := context.WithTimeout(dbCtx, 5*time.Second)
			err := insertNewJob(opCtx, stmts, job)
			opCancel()

			if err != nil {
				return fmt.Errorf("failed to insert job %s: %w", job.ID, err)
			} else {
				// Spawn job manager after successful persistence
				go runJobManager(dbCtx, job, jobUpdates, errorLogger)
			}

		case update := <-jobUpdates:
			// Create a timeout context for this write operation
			opCtx, opCancel := context.WithTimeout(dbCtx, 5*time.Second)
			defer opCancel()
			if err := handleJobUpdate(opCtx, db, stmts, update); err != nil {
				return fmt.Errorf("failed to handle update for job %s: %w", update.JobID, err)
			}
		}
	}
}

// preparedStatements holds all prepared statements for the database manager
type preparedStatements struct {
	insertJob           *sql.Stmt
	updateJobState      *sql.Stmt
	updateJobProgress   *sql.Stmt
	insertFailure       *sql.Stmt
	getProcessingJobs   *sql.Stmt
	updateJobTimestamps *sql.Stmt
}

func prepareStatements(ctx context.Context, db *sql.DB) (*preparedStatements, error) {
	stmts := &preparedStatements{}
	var err error

	if stmts.insertJob, err = db.PrepareContext(ctx, `
		INSERT INTO jobs (id, start_url, max_depth, state, created_at, updated_at, options)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`); err != nil {
		return nil, fmt.Errorf("prepare insertJob: %w", err)
	}

	if stmts.updateJobState, err = db.PrepareContext(ctx, `
		UPDATE jobs SET state = ?, updated_at = ? WHERE id = ?
	`); err != nil {
		return nil, fmt.Errorf("prepare updateJobState: %w", err)
	}

	if stmts.updateJobProgress, err = db.PrepareContext(ctx, `
		UPDATE jobs SET
			progress_total = progress_total + ?,
			progress_processed = progress_processed + ?,
			progress_failed = progress_failed + ?,
			updated_at = ?
		WHERE id = ?
	`); err != nil {
		return nil, fmt.Errorf("prepare updateJobProgress: %w", err)
	}

	if stmts.insertFailure, err = db.PrepareContext(ctx, `
		INSERT INTO url_failure_log (job_id, url, error_message)
		VALUES (?, ?, ?)
	`); err != nil {
		return nil, fmt.Errorf("prepare insertFailure: %w", err)
	}

	if stmts.getProcessingJobs, err = db.PrepareContext(ctx, `
		SELECT id, start_url, max_depth, state, created_at, updated_at, options,
		       progress_total, progress_processed, progress_failed
		FROM jobs WHERE state = ?
	`); err != nil {
		return nil, fmt.Errorf("prepare getProcessingJobs: %w", err)
	}

	if stmts.updateJobTimestamps, err = db.PrepareContext(ctx, `
		UPDATE jobs SET updated_at = ? WHERE id = ?
	`); err != nil {
		return nil, fmt.Errorf("prepare updateJobTimestamps: %w", err)
	}

	return stmts, nil
}

func (s *preparedStatements) close() error {
	var errs []error

	if err := s.insertJob.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close insertJob: %w", err))
	}
	if err := s.updateJobState.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close updateJobState: %w", err))
	}
	if err := s.updateJobProgress.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close updateJobProgress: %w", err))
	}
	if err := s.insertFailure.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close insertFailure: %w", err))
	}
	if err := s.getProcessingJobs.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close getProcessingJobs: %w", err))
	}
	if err := s.updateJobTimestamps.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close updateJobTimestamps: %w", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors closing statements: %v", errs)
	}
	return nil
}

// insertNewJob persists a new job to the database
func insertNewJob(opCtx context.Context, stmts *preparedStatements, job types.Job) error {
	optionsJSON, err := json.Marshal(job.Options)
	if err != nil {
		return fmt.Errorf("failed to marshal options: %w", err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	result, err := stmts.insertJob.ExecContext(opCtx,
		job.ID,
		job.StartURL.String(),
		job.MaxDepth,
		job.State,
		now,
		now,
		string(optionsJSON),
	)
	if err != nil {
		return fmt.Errorf("failed to execute insert: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("job insert failed: no rows affected")
	}

	return nil
}

// handleJobUpdate processes a job update and persists the changes
func handleJobUpdate(opCtx context.Context, db *sql.DB, stmts *preparedStatements, update types.JobUpdate) error {
	// Handle URL failure - this needs to be atomic
	if update.Failure != nil {
		// Start a transaction to ensure failure logging and progress update are atomic
		tx, err := db.BeginTx(opCtx, nil)
		if err != nil {
			return fmt.Errorf("failed to begin transaction: %w", err)
		}
		defer tx.Rollback() // Rollback is no-op if transaction is committed

		// Insert failure record
		if _, err := tx.StmtContext(opCtx, stmts.insertFailure).ExecContext(opCtx,
			update.Failure.JobID,
			update.Failure.URL.String(),
			update.Failure.ErrorMessage,
		); err != nil {
			return fmt.Errorf("failed to insert failure: %w", err)
		}

		// Update progress to reflect failure
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := tx.StmtContext(opCtx, stmts.updateJobProgress).ExecContext(opCtx,
			0, // total doesn't increase for failures
			0, // processed doesn't increase for failures
			1, // failed count increases
			now,
			update.JobID,
		); err != nil {
			return fmt.Errorf("failed to update progress for failure: %w", err)
		}

		// Commit the transaction
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit transaction: %w", err)
		}
		return nil
	}

	// Handle discovered URLs and successful fetch
	if update.DiscoveredURLs > 0 || update.URL != nil {
		now := time.Now().UTC().Format(time.RFC3339)
		// Update progress counts
		processedCount := 0
		if update.URL != nil {
			processedCount = 1
		}
		discoveredCount := update.DiscoveredURLs

		if _, err := stmts.updateJobProgress.ExecContext(opCtx,
			discoveredCount, // total increases by discovered count
			processedCount,  // processed increases by 1 for this URL
			0,               // no failures
			now,
			update.JobID,
		); err != nil {
			return fmt.Errorf("failed to update progress: %w", err)
		}
	}

	// Handle final state update
	if update.State != types.JobState(0) { // State is set
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := stmts.updateJobState.ExecContext(opCtx, update.State, now, update.JobID); err != nil {
			return fmt.Errorf("failed to update state: %w", err)
		}
	}

	return nil
}

// runJobManager is a placeholder for the per-job coordinator (Tier 2)
func runJobManager(ctx context.Context, job types.Job, jobUpdates chan<- types.JobUpdate, errorLogger func(error)) {
	// TODO: Implement job manager logic
	// For now, log that it would be spawned
	errorLogger(fmt.Errorf("runJobManager not yet implemented for job %s", job.ID))
}

func resumeProcessingJobs(opCtx context.Context, db *sql.DB, stmts *preparedStatements, jobUpdates chan<- types.JobUpdate, errorLogger func(error)) error {
	processingState := types.JobStateProcessing
	rows, err := stmts.getProcessingJobs.QueryContext(opCtx, processingState)
	if err != nil {
		return fmt.Errorf("failed to query processing jobs: %w", err)
	}
	defer rows.Close()

	var resumedJobs []types.Job
	count := 0

	for rows.Next() {
		var job types.Job
		var startURLStr, optionsJSON string
		var createdAt, updatedAt string

		err := rows.Scan(
			&job.ID,
			&startURLStr,
			&job.MaxDepth,
			&job.State,
			&createdAt,
			&updatedAt,
			&optionsJSON,
			&job.Progress.TotalURLs,
			&job.Progress.ProcessedURLs,
			&job.Progress.FailedURLs,
		)
		if err != nil {
			return fmt.Errorf("failed to scan job row: %w", err)
		}

		job.StartURL, err = url.Parse(startURLStr)
		if err != nil {
			return fmt.Errorf("failed to parse start URL %s: %w", startURLStr, err)
		}

		if err := json.Unmarshal([]byte(optionsJSON), &job.Options); err != nil {
			return fmt.Errorf("failed to unmarshal options for job %s: %w", job.ID, err)
		}

		// Parse timestamps
		job.CreatedAt, err = time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return fmt.Errorf("failed to parse created_at for job %s: %w", job.ID, err)
		}
		job.UpdatedAt, err = time.Parse(time.RFC3339, updatedAt)
		if err != nil {
			return fmt.Errorf("failed to parse updated_at for job %s: %w", job.ID, err)
		}

		resumedJobs = append(resumedJobs, job)
		count++
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("error iterating job rows: %w", err)
	}

	if count > 0 {
		// Spawn job managers directly for resumed jobs (so that we don't duplicate jobs in the DB)
		for _, job := range resumedJobs {
			go runJobManager(opCtx, job, jobUpdates, errorLogger)
		}
	}

	return nil
}

// QueryJobs fetches jobs from the database with optional state filtering
func QueryJobs(ctx context.Context, db *sql.DB, stateFilter string) ([]types.Job, error) {
	query := `
		SELECT id, start_url, max_depth, state, created_at, updated_at, options,
			   progress_total, progress_processed, progress_failed
		FROM jobs
	`
	var args []interface{}

	if stateFilter != "" {
		var state types.JobState
		switch stateFilter {
		case "pending":
			state = types.JobStatePending
		case "processing":
			state = types.JobStateProcessing
		case "done":
			state = types.JobStateDone
		case "failed":
			state = types.JobStateFailed
		default:
			return nil, fmt.Errorf("invalid state filter: %s", stateFilter)
		}
		query += " WHERE state = ?"
		args = append(args, state)
	}

	query += " ORDER BY created_at DESC"

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query jobs: %w", err)
	}
	defer rows.Close()

	var jobs []types.Job
	for rows.Next() {
		var job types.Job
		var startURLStr, optionsJSON, createdAt, updatedAt string

		err := rows.Scan(
			&job.ID,
			&startURLStr,
			&job.MaxDepth,
			&job.State,
			&createdAt,
			&updatedAt,
			&optionsJSON,
			&job.Progress.TotalURLs,
			&job.Progress.ProcessedURLs,
			&job.Progress.FailedURLs,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job row: %w", err)
		}

		job.StartURL, err = url.Parse(startURLStr)
		if err != nil {
			return nil, fmt.Errorf("failed to parse start URL %s: %w", startURLStr, err)
		}

		if err := json.Unmarshal([]byte(optionsJSON), &job.Options); err != nil {
			return nil, fmt.Errorf("failed to unmarshal options for job %s: %w", job.ID, err)
		}

		job.CreatedAt, err = time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return nil, fmt.Errorf("failed to parse created_at for job %s: %w", job.ID, err)
		}
		job.UpdatedAt, err = time.Parse(time.RFC3339, updatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to parse updated_at for job %s: %w", job.ID, err)
		}

		jobs = append(jobs, job)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating job rows: %w", err)
	}

	return jobs, nil
}

// GetJob fetches a single job by ID from the database
func GetJob(ctx context.Context, db *sql.DB, jobID string) (*types.Job, error) {
	query := `
		SELECT id, start_url, max_depth, state, created_at, updated_at, options,
			   progress_total, progress_processed, progress_failed
		FROM jobs
		WHERE id = ?
	`

	var job types.Job
	var startURLStr, optionsJSON, createdAt, updatedAt string

	err := db.QueryRowContext(ctx, query, jobID).Scan(
		&job.ID,
		&startURLStr,
		&job.MaxDepth,
		&job.State,
		&createdAt,
		&updatedAt,
		&optionsJSON,
		&job.Progress.TotalURLs,
		&job.Progress.ProcessedURLs,
		&job.Progress.FailedURLs,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to query job: %w", err)
	}

	job.StartURL, err = url.Parse(startURLStr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse start URL %s: %w", startURLStr, err)
	}

	if err := json.Unmarshal([]byte(optionsJSON), &job.Options); err != nil {
		return nil, fmt.Errorf("failed to unmarshal options for job %s: %w", job.ID, err)
	}

	job.CreatedAt, err = time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return nil, fmt.Errorf("failed to parse created_at for job %s: %w", job.ID, err)
	}
	job.UpdatedAt, err = time.Parse(time.RFC3339, updatedAt)
	if err != nil {
		return nil, fmt.Errorf("failed to parse updated_at for job %s: %w", job.ID, err)
	}

	return &job, nil
}

// GetJobFailures fetches failure logs for a specific job
func GetJobFailures(ctx context.Context, db *sql.DB, jobID string) ([]types.URLFailure, error) {
	query := `
		SELECT url, error_message
		FROM url_failure_log
		WHERE job_id = ?
		ORDER BY rowid DESC
	`

	rows, err := db.QueryContext(ctx, query, jobID)
	if err != nil {
		return nil, fmt.Errorf("failed to query failures: %w", err)
	}
	defer rows.Close()

	var failures []types.URLFailure
	for rows.Next() {
		var failure types.URLFailure
		var urlStr string

		err := rows.Scan(&urlStr, &failure.ErrorMessage)
		if err != nil {
			return nil, fmt.Errorf("failed to scan failure row: %w", err)
		}

		failure.URL, err = url.Parse(urlStr)
		if err != nil {
			log.Printf("Warning: failed to parse failed URL %s: %v", urlStr, err)
			continue
		}
		failure.JobID = jobID

		failures = append(failures, failure)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating failure rows: %w", err)
	}

	return failures, nil
}
