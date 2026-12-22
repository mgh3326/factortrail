package getbars

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type fakeStore struct {
	data  StoreData
	calls []StoreQuery
	err   error
}

func (f *fakeStore) ReadGetBars(_ context.Context, q StoreQuery) (StoreData, error) {
	f.calls = append(f.calls, q)
	if f.err != nil {
		return StoreData{}, f.err
	}
	return f.data, nil
}

type fixtureRequest struct {
	Symbol string  `json:"symbol"`
	Market string  `json:"market"`
	TF     string  `json:"tf"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Limit  *int    `json:"limit"`
	Cursor *string `json:"cursor"`
}

type fixtureStore struct {
	Daily    []map[string]any `json:"daily"`
	Minutes  []map[string]any `json:"minutes"`
	Earliest *string          `json:"earliest"`
	Coverage []struct {
		From  string `json:"from"`
		Until string `json:"until"`
	} `json:"coverage"`
	MinutesError bool `json:"minutes_error"`
}

type fixtureFile struct {
	Request  fixtureRequest  `json:"request"`
	Store    fixtureStore    `json:"store"`
	Response json.RawMessage `json:"response"`
}

func optStringField(m map[string]any, key string) *string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	s := v.(string)
	return new(s)
}

func timeField(t *testing.T, m map[string]any, key string) time.Time {
	t.Helper()
	v, ok := m[key]
	if !ok || v == nil {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, v.(string))
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return parsed.UTC()
}

func optTimeField(t *testing.T, m map[string]any, key string) *time.Time {
	t.Helper()
	parsed := timeField(t, m, key)
	if parsed.IsZero() {
		return nil
	}
	return &parsed
}

func storeDataFromFixture(t *testing.T, s fixtureStore) StoreData {
	t.Helper()
	var data StoreData
	for _, row := range s.Daily {
		data.Daily = append(data.Daily, DailyBar{
			Time:   timeField(t, row, "time"),
			Venue:  optStringField(row, "venue"),
			Open:   optStringField(row, "open"),
			High:   optStringField(row, "high"),
			Low:    optStringField(row, "low"),
			Close:  optStringField(row, "close"),
			Volume: optStringField(row, "volume"),
			Source: optStringField(row, "source"),
		})
	}
	for _, row := range s.Minutes {
		data.Minutes = append(data.Minutes, MinuteBar{
			Time:             timeField(t, row, "time"),
			Venue:            optStringField(row, "venue"),
			SessionSegment:   optStringField(row, "session_segment"),
			Open:             optStringField(row, "open"),
			High:             optStringField(row, "high"),
			Low:              optStringField(row, "low"),
			Close:            optStringField(row, "close"),
			Volume:           optStringField(row, "volume"),
			Value:            optStringField(row, "value"),
			Source:           optStringField(row, "source"),
			RetrievedAt:      optTimeField(t, row, "retrieved_at"),
			BatchID:          optStringField(row, "batch_id"),
			RevisedAt:        optTimeField(t, row, "revised_at"),
			KrxOfficialClose: optStringField(row, "krx_official_close"),
			SourceEventAt:    optTimeField(t, row, "source_event_at"),
		})
	}
	if s.Earliest != nil {
		parsed, err := time.Parse(time.RFC3339Nano, *s.Earliest)
		if err != nil {
			t.Fatalf("earliest: %v", err)
		}
		parsed = parsed.UTC()
		data.Earliest = &parsed
	}
	for _, r := range s.Coverage {
		from, err := time.Parse(time.RFC3339Nano, r.From)
		if err != nil {
			t.Fatalf("coverage from: %v", err)
		}
		until, err := time.Parse(time.RFC3339Nano, r.Until)
		if err != nil {
			t.Fatalf("coverage until: %v", err)
		}
		data.Coverage = append(data.Coverage, CoverageRange{From: from.UTC(), Until: until.UTC()})
	}
	if s.MinutesError {
		data.MinutesErr = &ReadError{}
	}
	return data
}

func decodeUseNumber(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func normalizedResult(t *testing.T, result autotrader.Result) map[string]any {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return decodeUseNumber(t, raw)
}

// TestRecordedATResponses compares the direct reader with responses recorded
// from auto_trader origin/main read_get_bars using the same rows and clock.
func TestRecordedATResponses(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "at", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no recorded AT get_bars fixtures")
	}
	fixedNow := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	now := func() time.Time { return fixedNow }
	for _, file := range files {
		file := file
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var fixture fixtureFile
			if err := json.Unmarshal(raw, &fixture); err != nil {
				t.Fatal(err)
			}
			from, err := time.Parse(time.DateOnly, fixture.Request.From)
			if err != nil {
				t.Fatal(err)
			}
			to, err := time.Parse(time.DateOnly, fixture.Request.To)
			if err != nil {
				t.Fatal(err)
			}
			market := autotrader.GetBarsParamsMarket(fixture.Request.Market)
			params := &autotrader.GetBarsParams{
				Symbol: fixture.Request.Symbol,
				Market: &market,
				Tf:     autotrader.GetBarsParamsTf(fixture.Request.TF),
				From:   openapi_types.Date{Time: from},
				To:     openapi_types.Date{Time: to},
				Limit:  fixture.Request.Limit,
				Cursor: fixture.Request.Cursor,
			}
			store := &fakeStore{data: storeDataFromFixture(t, fixture.Store)}
			reader := Reader{Store: store, Now: now}
			got, err := reader.GetBars(context.Background(), params)
			if err != nil {
				t.Fatalf("GetBars: %v", err)
			}
			want := decodeUseNumber(t, fixture.Response)
			if !reflect.DeepEqual(normalizedResult(t, got), want) {
				gotJSON, _ := json.MarshalIndent(normalizedResult(t, got), "", "  ")
				wantJSON, _ := json.MarshalIndent(want, "", "  ")
				t.Fatalf("response mismatch\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
			if fixture.Request.TF == "5m" || fixture.Request.TF == "60m" {
				if len(store.calls) != 0 {
					t.Fatalf("unsupported timeframe read the store: %+v", store.calls)
				}
			} else if len(store.calls) != 1 {
				t.Fatalf("store calls = %d, want 1", len(store.calls))
			}
		})
	}
}

func TestUpbitWindowMarksCoveredEmptySlotsAsNoTrade(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, kst)
	reader := Reader{Store: &fakeStore{data: StoreData{Coverage: []CoverageRange{{From: start, Until: start.Add(time.Hour)}}}}, Now: func() time.Time { return start.Add(2 * time.Hour) }}
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	rows, _, err := ReadUpbit(context.Background(), reader, "KRW-BTC", "1h", day, day)
	if err != nil || len(rows) != 1 || rows[0].CoverageReason == nil || *rows[0].CoverageReason != autotrader.NoTradeMinutes || rows[0].OpenPrice != nil {
		t.Fatalf("covered empty Upbit slot = %+v, %v", rows, err)
	}
}

func TestUpbitDailyWindowUsesCoverageAtUTCSlotOpen(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	asOf := start.Add(72 * time.Hour)
	store := &fakeStore{data: StoreData{Coverage: []CoverageRange{{From: start, Until: start.Add(24 * time.Hour)}}}}
	reader := Reader{Store: store, Now: func() time.Time { return asOf }}
	rows, _, err := ReadUpbit(context.Background(), reader, "KRW-BTC", "1d", start, start)
	if err != nil || len(rows) != 1 || !rows[0].Time.Equal(start) || rows[0].CoverageReason == nil || *rows[0].CoverageReason != autotrader.NoTradeMinutes {
		t.Fatalf("covered empty Upbit daily slot = %+v, %v", rows, err)
	}
	if len(store.calls) != 1 || !store.calls[0].NeedCoverage || !store.calls[0].AsOf.Equal(asOf) {
		t.Fatalf("daily store query = %+v, want coverage through %s", store.calls, asOf)
	}
}
