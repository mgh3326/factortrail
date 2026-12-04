package collectionusage

import (
	"strings"
	"testing"
	"time"
)

func TestRedisTimestampEncodingOrdersOutOfOrderHits(t *testing.T) {
	earlier := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Second)
	if encodeTimestamp(earlier) >= encodeTimestamp(later) {
		t.Fatalf("timestamp encoding is not lexically ordered: %q >= %q", encodeTimestamp(earlier), encodeTimestamp(later))
	}
	decoded, err := decodeTimestamp(encodeTimestamp(later))
	if err != nil || !decoded.Equal(later) {
		t.Fatalf("decoded timestamp = %s, %v; want %s", decoded, err, later)
	}
	if !strings.Contains(redisRecordScript, "previous < ARGV[3]") || !strings.Contains(redisRecordScript, "SADD") {
		t.Fatal("Redis write does not preserve the maximum timestamp and deduplicate replayed hits")
	}
}
