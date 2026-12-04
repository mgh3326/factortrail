package board

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type CollectionStatusReader interface {
	Read(context.Context) (autotrader.CollectionStatus, error)
}

// MarkRead records a successful consumer use of a table by the board process.
func (s server) markCollectionRead(kind, table string) {
	if s.collectionUsage != nil {
		s.collectionUsage.Record(kind, table, time.Now())
	}
}

// WithCollectionStatus adds the read-only AT inventory tab and local usage
// observations. A nil reader leaves the tab visible with an unavailable state.
func WithCollectionStatus(reader CollectionStatusReader, usage *collectionusage.Usage) Option {
	return func(s *server) {
		s.collectionStatus = reader
		s.collectionUsage = usage
	}
}

type collectionStatusPageData struct {
	Available  bool
	Shared     bool
	Error      string
	AsOf       string
	Collectors []collectionCollectorView
	UsageHits  []collectionUsageView
}

type collectionUsageView struct {
	Kind, Collection, LastUsed, Count string
}

type collectionCollectorView struct {
	Job       string
	Verdict   string
	Consumers []collectionConsumerView
	Tables    []collectionTableView
	OnDemand  *collectionOnDemandView
	RunCount  string
}

type collectionConsumerView struct {
	Kind, LastUsed string
}

type collectionTableView struct {
	Name, Freshness, Reason, LatestAt, Rows1D, Rows7D string
}

type collectionOnDemandView struct {
	Success, P50, P95 string
}

func (s server) collectionStatusPage(w http.ResponseWriter, r *http.Request) {
	page := collectionStatusPageData{}
	s.collectionUsage.Refresh(r.Context())
	page.Shared = s.collectionUsage.Shared()
	page.UsageHits = collectionUsageViews(s.collectionUsage)
	if s.collectionStatus == nil {
		page.Error = "수집 상태 조회 설정이 없습니다."
	} else {
		status, err := s.collectionStatus.Read(r.Context())
		if err != nil {
			page.Error = "수집 상태를 불러올 수 없습니다."
		} else {
			page.Available = true
			page.AsOf = status.AsOf.In(time.Local).Format("2006-01-02 15:04:05 MST")
			page.Collectors = collectionCollectorViews(status.Collectors, s.collectionUsage)
		}
	}
	s.render(w, r, "collection-status", page, http.StatusOK)
}

func collectionUsageViews(usage *collectionusage.Usage) []collectionUsageView {
	hits := usage.Snapshot()
	out := make([]collectionUsageView, 0, len(hits))
	for _, hit := range hits {
		out = append(out, collectionUsageView{
			Kind: consumerKindLabel(hit.Kind), Collection: hit.Collection,
			LastUsed: hit.LastUsed.Local().Format("2006-01-02 15:04:05 MST"),
			Count:    strconv.FormatUint(hit.Count, 10),
		})
	}
	return out
}

func collectionCollectorViews(collectors []autotrader.CollectionStatusCollector, usage *collectionusage.Usage) []collectionCollectorView {
	out := make([]collectionCollectorView, 0, len(collectors))
	for _, collector := range collectors {
		view := collectionCollectorView{Job: collector.Job, Verdict: verdictLabel(collector.Verdict)}
		for _, consumer := range collector.Consumers {
			last := time.Time{}
			if observed := collector.LastUse[consumer.Kind]; observed.State == "observed" && observed.LastUsedAt != nil {
				last = *observed.LastUsedAt
			}
			for _, table := range collector.Tables {
				if used, ok := usage.LastUsed(consumer.Kind, table.Name); ok && used.After(last) {
					last = used
				}
			}
			text := "미확인"
			if !last.IsZero() {
				text = last.Local().Format("2006-01-02 15:04:05 MST")
			}
			view.Consumers = append(view.Consumers, collectionConsumerView{Kind: consumerKindLabel(consumer.Kind), LastUsed: text})
		}
		for _, table := range collector.Tables {
			row := collectionTableView{Name: table.Name, Freshness: freshnessLabel(table.Freshness)}
			if table.Reason != nil {
				row.Reason = *table.Reason
			}
			if table.LatestAt != nil {
				row.LatestAt = table.LatestAt.Local().Format("2006-01-02 15:04:05 MST")
			} else {
				row.LatestAt = "미확인"
			}
			row.Rows1D, row.Rows7D = optionalCount(table.Rows1D), optionalCount(table.Rows7D)
			view.Tables = append(view.Tables, row)
		}
		if collector.RunCount != nil {
			view.RunCount = optionalCount(collector.RunCount)
		} else {
			view.RunCount = "스케줄러 미관측"
		}
		if collector.OnDemand != nil {
			onDemand := &collectionOnDemandView{}
			if collector.OnDemand.Count != nil && collector.OnDemand.Filled != nil {
				if *collector.OnDemand.Count == 0 {
					onDemand.Success = "미확인"
				} else {
					onDemand.Success = formatPercent(*collector.OnDemand.Filled, *collector.OnDemand.Count)
				}
			} else {
				onDemand.Success = "미확인"
			}
			onDemand.P50 = optionalMS(collector.OnDemand.P50LatencyMS)
			onDemand.P95 = optionalMS(collector.OnDemand.P95LatencyMS)
			view.OnDemand = onDemand
		}
		out = append(out, view)
	}
	return out
}

func verdictLabel(verdict string) string {
	switch verdict {
	case "KEEP":
		return "유지"
	case "ON-DEMAND":
		return "요청 시 조회"
	case "RETIRE-candidate":
		return "중단 후보"
	default:
		return "미확인"
	}
}

func consumerKindLabel(kind string) string {
	switch kind {
	case "board":
		return "보드"
	case "mcp":
		return "MCP"
	case "strategy":
		return "전략"
	case "trigger":
		return "트리거"
	case "retro":
		return "회고"
	case "backtest":
		return "백테스트"
	default:
		return kind
	}
}

func freshnessLabel(freshness string) string {
	switch freshness {
	case "fresh":
		return "최신"
	case "late":
		return "지연"
	case "missing":
		return "누락"
	default:
		return "미확인"
	}
}

func optionalCount(value *int) string {
	if value == nil {
		return "미확인"
	}
	return strconv.Itoa(*value)
}

func optionalMS(value *int) string {
	if value == nil {
		return "미확인"
	}
	return strconv.Itoa(*value) + " ms"
}

func formatPercent(n, total int) string {
	if total <= 0 {
		return "미확인"
	}
	return strconv.Itoa(n*100/total) + "%"
}
