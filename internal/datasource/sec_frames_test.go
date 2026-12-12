package datasource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"finance/internal/datasource"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSECBulkDownloaderAndSave(t *testing.T) {
	downloader := datasource.NewSECBulkDownloader("TestAgent/1.0 (test@example.com)")
	downloader.SetMinDelay(0)
	downloader.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			if !strings.Contains(r.Header.Get("User-Agent"), "TestAgent") {
				t.Errorf("missing User-Agent header")
			}

			var payload interface{}
			switch {
			case strings.Contains(r.URL.Path, "company_tickers.json"):
				payload = map[string]interface{}{
					"0": map[string]interface{}{"cik_str": 320193, "ticker": "AAPL", "title": "Apple Inc."},
					"1": map[string]interface{}{"cik_str": 789019, "ticker": "MSFT", "title": "Microsoft Corp"},
				}
			case strings.Contains(r.URL.Path, "RevenueFromContractWithCustomerExcludingAssessedTax"):
				payload = datasource.SECFrameResponse{
					Tag: "RevenueFromContractWithCustomerExcludingAssessedTax",
					Data: []datasource.SECFrameItem{
						{CIK: 320193, EntityName: "APPLE INC", End: "2024-09-28", Val: 391035000000},
						{CIK: 789019, EntityName: "MICROSOFT CORP", End: "2024-06-30", Val: 245122000000},
					},
				}
			case strings.Contains(r.URL.Path, "NetIncomeLoss"):
				payload = datasource.SECFrameResponse{
					Tag: "NetIncomeLoss",
					Data: []datasource.SECFrameItem{
						{CIK: 320193, End: "2024-09-28", Val: 93736000000},
						{CIK: 789019, End: "2024-06-30", Val: 88136000000},
					},
				}
			case strings.Contains(r.URL.Path, "NetCashProvidedByUsedInOperatingActivities"):
				payload = datasource.SECFrameResponse{
					Data: []datasource.SECFrameItem{
						{CIK: 320193, End: "2024-09-28", Val: 118254000000},
					},
				}
			case strings.Contains(r.URL.Path, "PaymentsToAcquirePropertyPlantAndEquipment"):
				payload = datasource.SECFrameResponse{
					Data: []datasource.SECFrameItem{
						{CIK: 320193, End: "2024-09-28", Val: 9447000000},
					},
				}
			case strings.Contains(r.URL.Path, "/Assets/"):
				payload = datasource.SECFrameResponse{
					Data: []datasource.SECFrameItem{
						{CIK: 320193, End: "2024-09-28", Val: 364980000000},
						{CIK: 789019, End: "2024-06-30", Val: 512163000000},
					},
				}
			case strings.Contains(r.URL.Path, "/StockholdersEquity/"):
				payload = datasource.SECFrameResponse{
					Data: []datasource.SECFrameItem{
						{CIK: 320193, End: "2024-09-28", Val: 56950000000},
						{CIK: 789019, End: "2024-06-30", Val: 268477000000},
					},
				}
			case strings.Contains(r.URL.Path, "/CommonStockSharesOutstanding/"):
				payload = datasource.SECFrameResponse{
					Data: []datasource.SECFrameItem{
						{CIK: 320193, End: "2024-09-28", Val: 15116786000},
						{CIK: 789019, End: "2024-06-30", Val: 7433000000},
					},
				}
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("not found")),
				}, nil
			}

			b, _ := json.Marshal(payload)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(b)),
			}, nil
		}),
	})

	ds, err := downloader.DownloadAllUSAnnual(context.Background(), 2024)
	if err != nil {
		t.Fatalf("DownloadAllUSAnnual failed: %v", err)
	}
	if ds.TotalMatchedStocks != 2 || ds.CompleteReportsCount != 2 {
		t.Fatalf("expected 2 matched & 2 complete stocks, got matched=%d complete=%d", ds.TotalMatchedStocks, ds.CompleteReportsCount)
	}
	// Sorted by revenue descending: AAPL should be first
	if ds.Records[0].Stock.Symbol != "AAPL" {
		t.Errorf("expected AAPL first, got %s", ds.Records[0].Stock.Symbol)
	}
	if ds.Records[0].Report.FreeCashFlow != 118254000000-9447000000 {
		t.Errorf("unexpected FCF: %.0f", ds.Records[0].Report.FreeCashFlow)
	}

	tmpDir := t.TempDir()
	jsonPath, csvPath, err := datasource.SaveDataset(ds, tmpDir)
	if err != nil {
		t.Fatalf("SaveDataset failed: %v", err)
	}
	if _, err := os.Stat(jsonPath); err != nil {
		t.Errorf("JSON file missing: %v", err)
	}
	if _, err := os.Stat(csvPath); err != nil {
		t.Errorf("CSV file missing: %v", err)
	}
}

func TestSECBulkDebtNoDoubleCountAndCostOfRevGrossProfit(t *testing.T) {
	downloader := datasource.NewSECBulkDownloader("TestAgent/1.0 (test@example.com)")
	downloader.SetMinDelay(0)
	downloader.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			var payload interface{}
			switch {
			case strings.Contains(r.URL.Path, "company_tickers.json"):
				payload = map[string]interface{}{
					"0": map[string]interface{}{"cik_str": 1001, "ticker": "TEST", "title": "Test Corp"},
				}
			case strings.Contains(r.URL.Path, "RevenueFromContractWithCustomerExcludingAssessedTax"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 1000}}}
			case strings.Contains(r.URL.Path, "/CostOfGoodsAndServicesSold/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 600}}}
			case strings.Contains(r.URL.Path, "/NetIncomeLoss/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 150}}}
			case strings.Contains(r.URL.Path, "/Assets/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 2000}}}
			case strings.Contains(r.URL.Path, "/StockholdersEquity/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 1200}}}
			case strings.Contains(r.URL.Path, "/CommonStockSharesOutstanding/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 100}}}
			case strings.Contains(r.URL.Path, "/LongTermDebt/"):
				// Combined LongTermDebt (300) already includes LongTermDebtCurrent (50)!
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 300}}}
			case strings.Contains(r.URL.Path, "/LongTermDebtCurrent/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 50}}}
			case strings.Contains(r.URL.Path, "/ShortTermBorrowings/"):
				payload = datasource.SECFrameResponse{Data: []datasource.SECFrameItem{{CIK: 1001, End: "2024-12-31", Val: 20}}}
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("not found"))}, nil
			}
			b, _ := json.Marshal(payload)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b))}, nil
		}),
	})

	ds, err := downloader.DownloadAllUSAnnual(context.Background(), 2024)
	if err != nil {
		t.Fatalf("DownloadAllUSAnnual: %v", err)
	}
	if len(ds.Records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(ds.Records))
	}
	rep := ds.Records[0].Report
	if rep.GrossProfit != 400 {
		t.Errorf("expected GrossProfit = Revenue(1000) - CostOfRev(600) = 400, got %.2f", rep.GrossProfit)
	}
	// TotalDebt must be LongTermDebt(300) + ShortTermBorrowings(20) = 320 (NOT 370 double-counting LongTermDebtCurrent!)
	if rep.TotalDebt != 320 {
		t.Errorf("expected TotalDebt=320 without double-counting LongTermDebtCurrent, got %.2f", rep.TotalDebt)
	}
}
