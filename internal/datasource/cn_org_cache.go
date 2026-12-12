package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// CNOrgInfo caches an A-share company's ownership nature (SOE vs private), actual controller, and primary sector.
type CNOrgInfo struct {
	Symbol           string `json:"symbol"`
	OrgForm          string `json:"org_form"`
	ControlHolder    string `json:"control_holder"`
	ActualController string `json:"actual_controller"`
	MainBusiness     string `json:"main_business,omitempty"`
	BoardName1       string `json:"board_name_1"`
	Ownership        string `json:"ownership"` // 央企 / 地方国企 / 民营企业 / 外资港澳台 / 公众无实控
	IsSOE            bool   `json:"is_soe"`
}

// CNOrgCache resolves and persists A-share ownership metadata from Eastmoney RPT_F10_ORG_BASICINFO.
type CNOrgCache struct {
	path    string
	client  *EastmoneyClient
	mu      sync.Mutex
	entries map[string]CNOrgInfo
	dirty   bool
}

// NewCNOrgCache loads any previously cached ownership entries from disk.
func NewCNOrgCache(cachePath string) *CNOrgCache {
	c := &CNOrgCache{
		path:    cachePath,
		client:  NewEastmoneyClient(),
		entries: make(map[string]CNOrgInfo),
	}
	if cachePath != "" {
		if raw, err := os.ReadFile(cachePath); err == nil {
			_ = json.Unmarshal(raw, &c.entries)
		}
	}
	return c
}

// SetHTTPClient overrides the HTTP client (useful for unit tests).
func (c *CNOrgCache) SetHTTPClient(hc *http.Client) {
	c.client.SetHTTPClient(hc)
	c.client.SetMinDelay(0)
}

// LookupCached returns CNOrgInfo strictly from the in-memory cache without any network call.
func (c *CNOrgCache) LookupCached(symbol string) (CNOrgInfo, bool) {
	norm := NormalizeSymbol(symbol)
	c.mu.Lock()
	defer c.mu.Unlock()
	info, ok := c.entries[norm]
	if !ok || info.Ownership == "" {
		return CNOrgInfo{}, false
	}
	return info, true
}

// Lookup returns CNOrgInfo for a normalized A-share symbol (e.g. 600519.SH), fetching and caching on miss.
func (c *CNOrgCache) Lookup(ctx context.Context, symbol string) (CNOrgInfo, bool) {
	norm := NormalizeSymbol(symbol)
	if !strings.HasSuffix(norm, ".SH") && !strings.HasSuffix(norm, ".SZ") {
		return CNOrgInfo{}, false
	}

	c.mu.Lock()
	if info, ok := c.entries[norm]; ok && info.Ownership != "" {
		c.mu.Unlock()
		return info, true
	}
	c.mu.Unlock()

	rows, err := c.client.fetchReportTableSorted(ctx, "RPT_F10_ORG_BASICINFO", fmt.Sprintf(`(SECUCODE="%s")`, norm), "", 0, 1)
	if err != nil || len(rows) == 0 {
		return CNOrgInfo{}, false
	}
	r := rows[0]
	orgForm := strings.TrimSpace(mapString(r, "ORG_FORM"))
	ctrlHolder := strings.TrimSpace(mapString(r, "CONTROL_HOLDER"))
	realCtrl := strings.TrimSpace(mapString(r, "REAL_CONTROLER"))
	mainBiz := strings.TrimSpace(mapString(r, "MAIN_BUSINESS"))
	board1 := strings.TrimSpace(mapString(r, "BOARD_NAME_1LEVEL"))

	ownership, isSOE := ClassifyCNOwnership(orgForm, ctrlHolder, realCtrl)
	info := CNOrgInfo{
		Symbol:           norm,
		OrgForm:          orgForm,
		ControlHolder:    ctrlHolder,
		ActualController: realCtrl,
		MainBusiness:     mainBiz,
		BoardName1:       board1,
		Ownership:        ownership,
		IsSOE:            isSOE,
	}

	c.mu.Lock()
	c.entries[norm] = info
	c.dirty = true
	c.mu.Unlock()

	return info, true
}

// Save atomically persists newly fetched ownership records to disk.
func (c *CNOrgCache) Save() error {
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

// ClassifyCNOwnership maps Eastmoney ORG_FORM, CONTROL_HOLDER, and REAL_CONTROLER into
// standardized ownership labels (央企 / 地方国企 / 民营企业 / 外资港澳台 / 公众无实控) and an IsSOE boolean.
func ClassifyCNOwnership(orgForm, controlHolder, actualController string) (string, bool) {
	all := orgForm + " " + controlHolder + " " + actualController

	// 1. Central SOE (央企)
	for _, kw := range []string{"央企", "中央国有", "国务院国有资产", "国务院国资委", "中华人民共和国财政部", "中央汇金"} {
		if strings.Contains(all, kw) {
			return "央企", true
		}
	}
	// 2. Local SOE (地方国企)
	for _, kw := range []string{"地方国有", "国有企业", "国有控股", "国资委", "国有资产监督管理", "人民政府", "财政厅", "财政局", "国资办", "国有资本"} {
		if strings.Contains(all, kw) {
			return "地方国企", true
		}
	}
	// 3. Foreign / HK-Macau-Taiwan controlled (non-SOE)
	for _, kw := range []string{"外资", "外商", "港澳台"} {
		if strings.Contains(orgForm, kw) {
			return "外资/港澳台", false
		}
	}
	// 4. Private enterprise (民营企业)
	for _, kw := range []string{"民企", "民营", "私营", "集体"} {
		if strings.Contains(orgForm, kw) {
			return "民营企业", false
		}
	}
	if actualController != "" && actualController != "无" && actualController != "--" {
		return "民营企业", false
	}
	return "公众/无实控", false
}
