package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"time"

	"archiver/internal/fetcher"

	"github.com/go-rod/rod"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("Usage: server <url>")
	}

	targetURL, err := url.Parse(os.Args[1])
	if err != nil {
		log.Fatalf("Invalid URL: %v", err)
	}

	browser := rod.New().MustConnect()
	defer browser.MustClose()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	outputDir, err := os.MkdirTemp("", "archiver-*")
	if err != nil {
		log.Fatalf("Failed to create temp dir: %v", err)
	}
	fmt.Printf("Output directory: %s\n", outputDir)

	html, links, err := fetcher.PageFetch(ctx, browser, targetURL, outputDir)
	if err != nil {
		log.Fatalf("Fetch failed: %v", err)
	}

	fmt.Println("=== HTML (first 500 chars) ===")
	if len(html) > 500 {
		fmt.Println(html[:500])
	} else {
		fmt.Println(html)
	}

	fmt.Printf("\n=== Found %d links ===\n", len(links))
	for i, link := range links {
		fmt.Printf("%d: %s\n", i+1, link.String())
	}
}
