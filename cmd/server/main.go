package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"archiver/internal/db"
	httpserver "archiver/internal/http"
	"archiver/internal/types"
)

func main() {
	port := flag.String("port", "8080", "HTTP server port")
	dataDir := flag.String("data-dir", "./data", "Data directory for archives")
	dbPath := flag.String("db", "./data/archiver.db", "Database file path")
	templatesDir := flag.String("templates-dir", "./templates", "Templates directory")
	flag.Parse()

	// Create data directory if it doesn't exist
	if err := os.MkdirAll(*dataDir, 0755); err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}

	// Open database
	database, err := db.OpenDatabase(*dbPath)
	if err != nil {
		log.Fatalf("Failed to open database: %v", err)
	}
	defer database.Close()

	// Initialize global channels
	newJobs := make(chan types.Job, types.MaxURLQueueSize)
	jobUpdates := make(chan types.JobUpdate, types.MaxDBUpdates)

	// Start database manager goroutine
	go func() {
		errorLogger := func(err error) {
			log.Printf("Database manager error: %v", err)
		}
		if err := db.RunDatabaseManager(database, newJobs, jobUpdates, errorLogger); err != nil {
			log.Fatalf("Database manager failed: %v", err)
		}
	}()

	// Create HTTP server (Tier 1)
	mux := http.NewServeMux()
	server, err := httpserver.NewServer(database, newJobs, *dataDir, *templatesDir)
	if err != nil {
		log.Fatalf("Failed to create HTTP server: %v", err)
	}

	server.RegisterRoutes(mux)

	addr := ":" + *port
	log.Printf("Starting HTTP server on %s", addr)
	log.Printf("Data directory: %s", *dataDir)
	log.Printf("Templates directory: %s", *templatesDir)

	log.Printf("Database: %s", *dbPath)
	log.Printf("Archiver system started successfully")

	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
