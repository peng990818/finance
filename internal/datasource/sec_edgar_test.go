package datasource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"finance/internal/datasource"
)

func TestSECEdgarComparativePeriodAndNonCalendarFY(t *testing.T) {
	client := datasource.NewSECEdgarClient("TestAgent/1.0 (test@example.com)")
	client.SetMinDelay(0)
	client.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			var payload interface{}
			switch {
			case strings.Contains(r.URL.Path, "company_tickers.json"):
				payload = map[string]interface{}{
					"0": map[string]interface{}{"cik_str": 320193, "ticker": "AAPL", "title": "Apple Inc."},
				}
			case strings.Contains(r.URL.Path, "CIK0000320193.json"):
				// Simulate a real FY2024 10-K (Apple FY ends late September) containing:
				// 1. Comparative FY2022 & FY2023 rows that ALSO have fy=2024 & filed="2024-11-01"
				// 2. A 90-day Q4 segment row inside the 10-K that must be ignored
				// 3. Combined LongTermDebt + LongTermDebtCurrent (must NOT double-count)
				// 4. CostOfGoodsAndServicesSold without GrossProfit tag
				payload = map[string]interface{}{
					"entityName": "Apple Inc.",
					"facts": map[string]interface{}{
						"us-gaap": map[string]interface{}{
							"RevenueFromContractWithCustomerExcludingAssessedTax": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"start": "2023-10-01", "end": "2024-09-28", "val": 391035e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
										// Comparative prior year inside the SAME 2024 10-K (same fy=2024 and same filed date!)
										{"start": "2022-09-25", "end": "2023-09-30", "val": 383285e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
										// Q4 90-day segment inside 10-K (must be filtered out by duration check)
										{"start": "2024-06-30", "end": "2024-09-28", "val": 94930e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
							"CostOfGoodsAndServicesSold": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"start": "2023-10-01", "end": "2024-09-28", "val": 210352e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
										{"start": "2022-09-25", "end": "2023-09-30", "val": 214137e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
							"NetIncomeLoss": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"start": "2023-10-01", "end": "2024-09-28", "val": 93736e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
										{"start": "2022-09-25", "end": "2023-09-30", "val": 96995e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
							"LongTermDebt": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"end": "2024-09-28", "val": 96662e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
							"LongTermDebtCurrent": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"end": "2024-09-28", "val": 10912e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
							"ShortTermBorrowings": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"end": "2024-09-28", "val": 9967e6, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
							"CommonStockSharesOutstanding": map[string]interface{}{
								"units": map[string]interface{}{
									"shares": []map[string]interface{}{
										{"end": "2024-09-28", "val": 15116786000, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
										{"end": "2023-09-30", "val": 15550061000, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2024-11-01"},
									},
								},
							},
						},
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

	_, reports, err := client.FetchAnnualReports(context.Background(), "AAPL")
	if err != nil {
		t.Fatalf("FetchAnnualReports failed: %v", err)
	}
	if len(reports) != 2 {
		t.Fatalf("expected 2 reports (FY2023 and FY2024), got %d", len(reports))
	}

	r23, r24 := reports[0], reports[1]
	if r23.FiscalYear != 2023 || r23.Revenue != 383285e6 {
		t.Errorf("FY2023 comparative row parsed incorrectly: fy=%d rev=%.0f", r23.FiscalYear, r23.Revenue)
	}
	if r24.FiscalYear != 2024 || r24.Revenue != 391035e6 {
		t.Errorf("FY2024 row was overwritten by comparative or Q4 row: fy=%d rev=%.0f", r24.FiscalYear, r24.Revenue)
	}
	expectedEnd24 := time.Date(2024, 9, 28, 0, 0, 0, 0, time.UTC)
	if !r24.PeriodEnd.Equal(expectedEnd24) {
		t.Errorf("expected real non-calendar PeriodEnd %s, got %s", expectedEnd24.Format("2006-01-02"), r24.PeriodEnd.Format("2006-01-02"))
	}
	if r24.GrossProfit != 391035e6-210352e6 {
		t.Errorf("expected GrossProfit = Revenue - CostOfRevenue, got %.0f", r24.GrossProfit)
	}
	// TotalDebt must be LongTermDebt (96662M) + ShortTermBorrowings (9967M), NOT double-counting LongTermDebtCurrent (10912M)
	expectedDebt := 96662e6 + 9967e6
	if r24.TotalDebt != expectedDebt {
		t.Errorf("expected TotalDebt=%.0f without double-counting LongTermDebtCurrent, got %.0f", expectedDebt, r24.TotalDebt)
	}
}

func TestSECEdgarSICSectorAndQuarterlyTTM(t *testing.T) {
	client := datasource.NewSECEdgarClient("TestAgent/1.0 (test@example.com)")
	client.SetMinDelay(0)
	client.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			var payload interface{}
			switch {
			case strings.Contains(r.URL.Path, "company_tickers.json"):
				payload = map[string]interface{}{
					"0": map[string]interface{}{"cik_str": 19617, "ticker": "JPM", "title": "JPMorgan Chase & Co."},
				}
			case strings.Contains(r.URL.Path, "submissions/CIK0000019617.json"):
				payload = map[string]interface{}{
					"sic":            "6021",
					"sicDescription": "NATIONAL COMMERCIAL BANKS",
				}
			case strings.Contains(r.URL.Path, "CIK0000019617.json"):
				payload = map[string]interface{}{
					"entityName": "JPMorgan Chase & Co.",
					"facts": map[string]interface{}{
						"us-gaap": map[string]interface{}{
							"Revenues": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"start": "2024-01-01", "end": "2024-12-31", "val": 160e9, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2025-02-15"},
										// 4 trailing quarters ending 2025-06-30 (newer than FY2024!) -> TTM = 42+43+45+46 = 176B
										{"start": "2024-07-01", "end": "2024-09-30", "val": 42e9, "fy": 2024, "fp": "Q3", "form": "10-Q", "filed": "2024-11-01"},
										{"start": "2024-10-01", "end": "2024-12-31", "val": 43e9, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2025-02-15"},
										{"start": "2025-01-01", "end": "2025-03-31", "val": 45e9, "fy": 2025, "fp": "Q1", "form": "10-Q", "filed": "2025-05-01"},
										{"start": "2025-04-01", "end": "2025-06-30", "val": 46e9, "fy": 2025, "fp": "Q2", "form": "10-Q", "filed": "2025-08-01"},
									},
								},
							},
							"NetIncomeLoss": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"start": "2024-01-01", "end": "2024-12-31", "val": 50e9, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2025-02-15"},
										{"start": "2024-07-01", "end": "2024-09-30", "val": 13e9, "fy": 2024, "fp": "Q3", "form": "10-Q", "filed": "2024-11-01"},
										{"start": "2024-10-01", "end": "2024-12-31", "val": 14e9, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2025-02-15"},
										{"start": "2025-01-01", "end": "2025-03-31", "val": 14e9, "fy": 2025, "fp": "Q1", "form": "10-Q", "filed": "2025-05-01"},
										{"start": "2025-04-01", "end": "2025-06-30", "val": 15e9, "fy": 2025, "fp": "Q2", "form": "10-Q", "filed": "2025-08-01"},
									},
								},
							},
							"StockholdersEquity": map[string]interface{}{
								"units": map[string]interface{}{
									"USD": []map[string]interface{}{
										{"end": "2024-12-31", "val": 340e9, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2025-02-15"},
										{"end": "2025-06-30", "val": 355e9, "fy": 2025, "fp": "Q2", "form": "10-Q", "filed": "2025-08-01"},
									},
								},
							},
							"CommonStockSharesOutstanding": map[string]interface{}{
								"units": map[string]interface{}{
									"shares": []map[string]interface{}{
										{"end": "2024-12-31", "val": 2.85e9, "fy": 2024, "fp": "FY", "form": "10-K", "filed": "2025-02-15"},
										{"end": "2025-06-30", "val": 2.80e9, "fy": 2025, "fp": "Q2", "form": "10-Q", "filed": "2025-08-01"},
									},
								},
							},
						},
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

	stock, reports, err := client.FetchAnnualReports(context.Background(), "JPM")
	if err != nil {
		t.Fatalf("FetchAnnualReports JPM failed: %v", err)
	}
	if stock.Sector != "Financials" || stock.Industry != "NATIONAL COMMERCIAL BANKS" {
		t.Errorf("expected SIC-resolved Financials sector, got sector=%q industry=%q", stock.Sector, stock.Industry)
	}
	if len(reports) != 2 {
		t.Fatalf("expected 1 FY + 1 TTM report, got %d", len(reports))
	}
	ttm := reports[1]
	if ttm.PeriodType != "TTM" {
		t.Fatalf("expected second report to be TTM, got %s", ttm.PeriodType)
	}
	if ttm.Revenue != 176e9 || ttm.NetIncome != 56e9 {
		t.Errorf("unexpected TTM totals: rev=%.0f ni=%.0f", ttm.Revenue, ttm.NetIncome)
	}
	if ttm.ShareholdersEquity != 355e9 || ttm.SharesOutstanding != 2.80e9 {
		t.Errorf("expected latest 10-Q balance sheet snapshot in TTM, got eq=%.0f sh=%.0f", ttm.ShareholdersEquity, ttm.SharesOutstanding)
	}
}
