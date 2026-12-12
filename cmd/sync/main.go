package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"finance/configs"
	"finance/internal/collector"
	"finance/internal/domain"
)

func main() {
	marketFlag := flag.String("market", "cn", "Target market to sync: cn, us, or all")
	year := flag.Int("year", 2025, "Single fiscal year to download (ignored if -years is set)")
	yearsFlag := flag.String("years", "", "Comma-separated fiscal years (e.g. 2016,2017,...,2025)")
	outDir := flag.String("out", "", "Output directory for synced financial statements (defaults to DATA_DIR)")
	flag.Parse()

	cfg := configs.Load()
	targetOut := *outDir
	if strings.TrimSpace(targetOut) == "" {
		targetOut = cfg.DataDir
	}

	years, err := parseYears(*year, *yearsFlag)
	if err != nil {
		log.Fatalf("invalid years: %v", err)
	}

	reg := collector.NewDefaultRegistry(cfg.SECUserAgent)
	var markets []domain.Market
	if strings.EqualFold(strings.TrimSpace(*marketFlag), "all") {
		markets = reg.Markets()
	} else {
		for _, part := range strings.Split(*marketFlag, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				markets = append(markets, domain.Market(strings.ToUpper(trimmed)))
			}
		}
	}

	for _, m := range markets {
		mc, err := reg.Get(m)
		if err != nil {
			log.Fatalf("collector lookup failed: %v", err)
		}
		for _, y := range years {
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			summary, sErr := mc.SyncAnnualDataset(ctx, y, targetOut)
			cancel()
			if sErr != nil {
				log.Fatalf("[%s] sync FY%d failed: %v", m, y, sErr)
			}
			fmt.Printf("\n================================================================================\n")
			fmt.Printf(" [%s] %d 年度财务三表同步完成 (%s | 耗时 %s)\n",
				summary.Market, summary.FiscalYear, mc.Name(), time.Since(start).Round(time.Millisecond))
			fmt.Printf("================================================================================\n")
			fmt.Printf("  匹配上市公司数: %d | 核心三表完整数: %d\n", summary.TotalMatchedStocks, summary.CompleteReportsCount)
			fmt.Printf("  JSON: %s\n", summary.JSONPath)
			if summary.CSVPath != "" {
				fmt.Printf("  CSV:  %s\n", summary.CSVPath)
			}
		}
	}
}

func parseYears(singleYear int, raw string) ([]int, error) {
	if strings.TrimSpace(raw) == "" {
		return []int{singleYear}, nil
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if strings.Contains(p, "..") {
			bounds := strings.SplitN(p, "..", 2)
			startY, err1 := strconv.Atoi(strings.TrimSpace(bounds[0]))
			endY, err2 := strconv.Atoi(strings.TrimSpace(bounds[1]))
			if err1 != nil || err2 != nil || startY > endY {
				return nil, fmt.Errorf("invalid range %q", p)
			}
			for y := startY; y <= endY; y++ {
				out = append(out, y)
			}
			continue
		}
		y, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid year %q: %w", p, err)
		}
		out = append(out, y)
	}
	return out, nil
}
