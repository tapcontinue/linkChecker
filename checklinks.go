package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type LinkChecker struct {
	RequestDelay time.Duration
	Timeout      time.Duration
	Client       *http.Client
}

type CheckResult struct {
	URL          string
	Text         string
	Type         string
	Status       string
	Reason       string
	FinalURL     string
	ResolvedPath string
}

type Results struct {
	BrokenLinks  []CheckResult
	WorkingLinks []CheckResult
	SkippedLinks []CheckResult
}

type ElementToCheck struct {
	URL  string
	Text string
	Type string
}

func NewLinkChecker() *LinkChecker {
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			ResponseHeaderTimeout: 10 * time.Second,
		},
	}

	return &LinkChecker{
		RequestDelay: 500 * time.Millisecond,
		Timeout:      10 * time.Second,
		Client:       client,
	}
}

func (lc *LinkChecker) CheckBrokenLinks(htmlFilePath string) (*Results, error) {
	file, err := os.Open(htmlFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open HTML file: %v", err)
	}
	defer file.Close()

	doc, err := html.Parse(file)
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %v", err)
	}

	elements := lc.extractElements(doc)
	baseDir := filepath.Dir(htmlFilePath)

	results := &Results{
		BrokenLinks:  make([]CheckResult, 0),
		WorkingLinks: make([]CheckResult, 0),
		SkippedLinks: make([]CheckResult, 0),
	}

	fmt.Printf("Checking %d URLs (links, images, scripts, etc.)...\n", len(elements))
	fmt.Println("Broken links will be shown immediately:\n")

	for _, element := range elements {
		if lc.shouldSkipLink(element.URL) {
			// Don't add mailto links to skipped_links to reduce noise
			if !strings.HasPrefix(element.URL, "mailto:") {
				results.SkippedLinks = append(results.SkippedLinks, CheckResult{
					URL:    element.URL,
					Text:   element.Text,
					Type:   element.Type,
					Status: "skipped",
					Reason: "Skipped (tel, javascript, or fragment)",
				})
			}
			continue
		}

		result := lc.checkSingleLink(element.URL, element.Text, element.Type, baseDir)

		if result.Status == "broken" {
			results.BrokenLinks = append(results.BrokenLinks, result)
			// Print broken links immediately
			fmt.Printf("BROKEN: %s (%s) - %s\n", result.URL, result.Type, result.Reason)
		} else {
			results.WorkingLinks = append(results.WorkingLinks, result)
		}

		// Be respectful to servers
		if strings.HasPrefix(element.URL, "http://") || strings.HasPrefix(element.URL, "https://") {
			time.Sleep(lc.RequestDelay)
		}
	}

	return results, nil
}

func (lc *LinkChecker) extractElements(n *html.Node) []ElementToCheck {
	var elements []ElementToCheck

	var extract func(*html.Node)
	extract = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "a":
				if href := getAttr(n, "href"); href != "" {
					text := extractText(n)
					if text == "" {
						text = fmt.Sprintf("Link to %s", href)
					}
					elements = append(elements, ElementToCheck{
						URL:  href,
						Text: text,
						Type: "link",
					})
				}
			case "img":
				if src := getAttr(n, "src"); src != "" {
					alt := getAttr(n, "alt")
					if alt == "" {
						alt = fmt.Sprintf("Image: %s", src)
					}
					elements = append(elements, ElementToCheck{
						URL:  src,
						Text: alt,
						Type: "image",
					})
				}
			case "video":
				if src := getAttr(n, "src"); src != "" {
					elements = append(elements, ElementToCheck{
						URL:  src,
						Text: fmt.Sprintf("Video: %s", src),
						Type: "video",
					})
				}
			case "audio":
				if src := getAttr(n, "src"); src != "" {
					elements = append(elements, ElementToCheck{
						URL:  src,
						Text: fmt.Sprintf("Audio: %s", src),
						Type: "audio",
					})
				}
			case "source":
				if src := getAttr(n, "src"); src != "" {
					elements = append(elements, ElementToCheck{
						URL:  src,
						Text: fmt.Sprintf("Source: %s", src),
						Type: "source",
					})
				}
			case "link":
				if href := getAttr(n, "href"); href != "" && getAttr(n, "rel") != "" {
					elements = append(elements, ElementToCheck{
						URL:  href,
						Text: fmt.Sprintf("Stylesheet/Link: %s", href),
						Type: "stylesheet/link",
					})
				}
			case "script":
				if src := getAttr(n, "src"); src != "" {
					elements = append(elements, ElementToCheck{
						URL:  src,
						Text: fmt.Sprintf("Script: %s", src),
						Type: "script",
					})
				}
			}
		}

		for c := n.FirstChild; c != nil; c = c.NextSibling {
			extract(c)
		}
	}

	extract(n)
	return elements
}

func getAttr(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if attr.Key == key {
			return strings.TrimSpace(attr.Val)
		}
	}
	return ""
}

func extractText(n *html.Node) string {
	var text strings.Builder
	var extract func(*html.Node)
	extract = func(n *html.Node) {
		if n.Type == html.TextNode {
			text.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			extract(c)
		}
	}
	extract(n)
	return strings.TrimSpace(text.String())
}

func (lc *LinkChecker) shouldSkipLink(href string) bool {
	skipPrefixes := []string{"mailto:", "tel:", "javascript:", "data:", "ftp:"}
	for _, prefix := range skipPrefixes {
		if strings.HasPrefix(href, prefix) {
			return true
		}
	}
	return strings.HasPrefix(href, "#")
}

func (lc *LinkChecker) checkSingleLink(urlStr, text, elementType, baseDir string) CheckResult {
	if strings.HasPrefix(urlStr, "http://") || strings.HasPrefix(urlStr, "https://") {
		return lc.checkExternalLink(urlStr, text, elementType)
	}
	return lc.checkLocalLink(urlStr, text, elementType, baseDir)
}

func (lc *LinkChecker) checkExternalLink(urlStr, text, elementType string) CheckResult {
	// Set User-Agent header
	req, err := http.NewRequest("HEAD", urlStr, nil)
	if err != nil {
		return CheckResult{
			URL:    urlStr,
			Text:   text,
			Type:   elementType,
			Status: "broken",
			Reason: fmt.Sprintf("Invalid URL: %v", err),
		}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LinkChecker/1.0)")

	resp, err := lc.Client.Do(req)
	if err != nil {
		return CheckResult{
			URL:    urlStr,
			Text:   text,
			Type:   elementType,
			Status: "broken",
			Reason: fmt.Sprintf("Request error: %v", err),
		}
	}
	defer resp.Body.Close()

	// Some servers don't support HEAD requests properly
	if resp.StatusCode == 405 {
		req, err = http.NewRequest("GET", urlStr, nil)
		if err != nil {
			return CheckResult{
				URL:    urlStr,
				Text:   text,
				Type:   elementType,
				Status: "broken",
				Reason: fmt.Sprintf("Invalid URL: %v", err),
			}
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LinkChecker/1.0)")

		resp, err = lc.Client.Do(req)
		if err != nil {
			return CheckResult{
				URL:    urlStr,
				Text:   text,
				Type:   elementType,
				Status: "broken",
				Reason: fmt.Sprintf("Request error: %v", err),
			}
		}
		defer resp.Body.Close()

		// Don't read the entire body, just close it
		io.Copy(io.Discard, resp.Body)
	}

	if resp.StatusCode >= 400 {
		return CheckResult{
			URL:      urlStr,
			Text:     text,
			Type:     elementType,
			Status:   "broken",
			Reason:   fmt.Sprintf("HTTP %d", resp.StatusCode),
			FinalURL: resp.Request.URL.String(),
		}
	}

	return CheckResult{
		URL:      urlStr,
		Text:     text,
		Type:     elementType,
		Status:   "working",
		Reason:   fmt.Sprintf("HTTP %d", resp.StatusCode),
		FinalURL: resp.Request.URL.String(),
	}
}

func (lc *LinkChecker) checkLocalLink(href, text, elementType, baseDir string) CheckResult {
	var filePath string

	if strings.HasPrefix(href, "/") {
		// Absolute path from web root - treat as relative to base_dir
		filePath = filepath.Join(baseDir, strings.TrimPrefix(href, "/"))
	} else {
		// Relative path
		filePath = filepath.Join(baseDir, href)
	}

	// Clean the path
	filePath = filepath.Clean(filePath)

	info, err := os.Stat(filePath)
	if err != nil {
		return CheckResult{
			URL:    href,
			Text:   text,
			Type:   elementType,
			Status: "broken",
			Reason: "Local file not found",
		}
	}

	if info.IsDir() {
		// Check if directory has an index file
		indexFiles := []string{"index.html", "index.htm", "default.html"}
		for _, indexFile := range indexFiles {
			indexPath := filepath.Join(filePath, indexFile)
			if _, err := os.Stat(indexPath); err == nil {
				return CheckResult{
					URL:          href,
					Text:         text,
					Type:         elementType,
					Status:       "working",
					Reason:       fmt.Sprintf("Directory with %s", indexFile),
					ResolvedPath: indexPath,
				}
			}
		}
		return CheckResult{
			URL:    href,
			Text:   text,
			Type:   elementType,
			Status: "broken",
			Reason: "Directory exists but no index file found",
		}
	}

	return CheckResult{
		URL:          href,
		Text:         text,
		Type:         elementType,
		Status:       "working",
		Reason:       "Local file exists",
		ResolvedPath: filePath,
	}
}

func (lc *LinkChecker) PrintResults(results *Results) {
	fmt.Printf("\n%s\n", strings.Repeat("=", 60))
	fmt.Println("LINK CHECKER RESULTS")
	fmt.Printf("%s\n", strings.Repeat("=", 60))

	totalLinks := len(results.BrokenLinks) + len(results.WorkingLinks) + len(results.SkippedLinks)

	fmt.Printf("Total links found: %d\n", totalLinks)
	fmt.Printf("Working links: %d\n", len(results.WorkingLinks))
	fmt.Printf("Broken links: %d\n", len(results.BrokenLinks))
	fmt.Printf("Skipped links: %d\n", len(results.SkippedLinks))

	if len(results.BrokenLinks) > 0 {
		fmt.Printf("\n%s\n", strings.Repeat("=", 60))
		fmt.Println("BROKEN LINKS:")
		fmt.Printf("%s\n", strings.Repeat("=", 60))
		for i, link := range results.BrokenLinks {
			fmt.Printf("%d. URL: %s\n", i+1, link.URL)
			fmt.Printf("   Type: %s\n", link.Type)
			fmt.Printf("   Text/Alt: \"%s\"\n", link.Text)
			fmt.Printf("   Reason: %s\n", link.Reason)
			if link.FinalURL != "" && link.FinalURL != link.URL {
				fmt.Printf("   Final URL: %s\n", link.FinalURL)
			}
			if link.ResolvedPath != "" {
				fmt.Printf("   Resolved path: %s\n", link.ResolvedPath)
			}
			fmt.Println()
		}
	}

	if len(results.SkippedLinks) > 0 {
		fmt.Printf("%s\n", strings.Repeat("=", 60))
		fmt.Println("SKIPPED LINKS:")
		fmt.Printf("%s\n", strings.Repeat("=", 60))
		for i, link := range results.SkippedLinks {
			fmt.Printf("%d. %s - %s\n", i+1, link.URL, link.Reason)
		}
	}
}

func main() {
	htmlFile := "index.html"
	if len(os.Args) > 1 {
		htmlFile = os.Args[1]
	}

	checker := NewLinkChecker()
	results, err := checker.CheckBrokenLinks(htmlFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	checker.PrintResults(results)

	// Return appropriate exit code
	if len(results.BrokenLinks) > 0 {
		os.Exit(1)
	}
}
