package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SECSICEntry caches a US company's official SEC SIC classification.
type SECSICEntry struct {
	CIK            int    `json:"cik"`
	SIC            string `json:"sic"`
	SICDescription string `json:"sic_description"`
	Sector         string `json:"sector"`
	Industry       string `json:"industry"`
}

// SECSICCache resolves and persists SEC SIC -> Sector/Industry mappings via data.sec.gov/submissions.
type SECSICCache struct {
	path      string
	client    *SECEdgarClient
	mu        sync.Mutex
	entries   map[string]SECSICEntry
	dirty     bool
}

// NewSECSICCache loads an existing SIC cache file (if present) and prepares SEC submissions lookups.
func NewSECSICCache(cachePath, userAgent string) *SECSICCache {
	c := &SECSICCache{
		path:    cachePath,
		client:  NewSECEdgarClient(userAgent),
		entries: make(map[string]SECSICEntry),
	}
	if cachePath != "" {
		if raw, err := os.ReadFile(cachePath); err == nil {
			_ = json.Unmarshal(raw, &c.entries)
		}
	}
	return c
}

// SetHTTPClient overrides the underlying HTTP client (useful for tests).
func (c *SECSICCache) SetHTTPClient(hc *http.Client) {
	c.client.SetHTTPClient(hc)
	c.client.SetMinDelay(0)
}

// LookupCached returns (sector, industry, true) strictly from the in-memory cache without any HTTP call.
func (c *SECSICCache) LookupCached(cik int) (string, string, bool) {
	if cik <= 0 {
		return "", "", false
	}
	key := strconv.Itoa(cik)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok && e.Sector != "" {
		return e.Sector, e.Industry, true
	}
	return "", "", false
}

// Lookup returns (sector, industry) for a CIK, using the local cache before querying SEC EDGAR.
func (c *SECSICCache) Lookup(ctx context.Context, cik int) (string, string) {
	if cik <= 0 {
		return "US Equity", "SEC Listed"
	}
	key := strconv.Itoa(cik)

	c.mu.Lock()
	if e, ok := c.entries[key]; ok && e.Sector != "" {
		c.mu.Unlock()
		return e.Sector, e.Industry
	}
	c.mu.Unlock()

	url := fmt.Sprintf("https://data.sec.gov/submissions/CIK%010d.json", cik)
	var meta secSubmissionMeta
	if err := c.client.getJSON(ctx, url, &meta); err != nil {
		return "US Equity", "SEC Listed"
	}
	industry := strings.TrimSpace(meta.SICDescription)
	if industry == "" {
		industry = "SEC Listed"
	}
	sector := mapSICToSector(meta.SIC, industry)

	c.mu.Lock()
	c.entries[key] = SECSICEntry{
		CIK:            cik,
		SIC:            meta.SIC,
		SICDescription: meta.SICDescription,
		Sector:         sector,
		Industry:       industry,
	}
	c.dirty = true
	c.mu.Unlock()

	return sector, industry
}

// Save atomically persists any newly fetched SIC entries to disk.
func (c *SECSICCache) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty || c.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return err
	}
	c.dirty = false
	return nil
}

// MapSICToSector exposes SEC SIC-to-sector mapping for callers and tests.
func MapSICToSector(sic, desc string) string {
	return mapSICToSector(sic, desc)
}

var _ = time.Second
