package analytics

import (
	"math/big"
	"testing"
	"time"
)

func TestAggregateHoursUsesExactFixedPointSemanticsAndOmitsEmptyBuckets(t *testing.T) {
	start := time.Date(2026, 7, 27, 23, 0, 0, 0, time.UTC)
	hours := []hourRow{
		testHour(start, "9", 100, 3),
		testHour(start.Add(2*time.Hour), "10", 200, 3),
	}
	points := aggregateHours(hours, MetricGasUtilization, IntervalHour, start.Add(3*time.Hour))
	if len(points) != 2 {
		t.Fatalf("points=%+v, want two source buckets and no fabricated gap", points)
	}
	if points[0].Value != "33.333333333333333333" || points[1].Value != "66.666666666666666667" {
		t.Fatalf("gas utilization points=%+v", points)
	}
}

func TestAggregateHoursUsesMondayUTCWeeksAndDerivedAverages(t *testing.T) {
	sunday := time.Date(2026, 7, 26, 23, 0, 0, 0, time.UTC)
	monday := sunday.Add(time.Hour)
	hours := []hourRow{
		testHour(sunday.AddDate(0, 0, -6).Truncate(24*time.Hour), "99", 10, 2),
		testHour(monday, "100", 20, 2),
	}
	points := aggregateHours(hours, MetricAverageTransactionFee, IntervalWeek, monday.AddDate(0, 0, 7))
	if len(points) != 2 {
		t.Fatalf("weekly points=%+v", points)
	}
	if got := points[0].BucketStart.Weekday(); got != time.Monday {
		t.Fatalf("week begins %s, want Monday UTC", got)
	}
	if points[0].Value != "5" || points[1].Value != "10" {
		t.Fatalf("derived average fee points=%+v", points)
	}
}

func TestChooseIntervalEnforcesFiveHundredPointLimit(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if interval, err := chooseInterval(from, from.Add(500*time.Hour), IntervalAuto); err != nil || interval != IntervalHour {
		t.Fatalf("500-hour auto interval=%s error=%v", interval, err)
	}
	if _, err := chooseInterval(from, from.Add(501*time.Hour), IntervalHour); err == nil {
		t.Fatal("explicit 501-hour range was accepted")
	}
	if interval, err := chooseInterval(from, from.Add(501*time.Hour), IntervalAuto); err != nil || interval != IntervalDay {
		t.Fatalf("501-hour auto interval=%s error=%v", interval, err)
	}
}

func TestSummaryPreservesHugeExactValues(t *testing.T) {
	points := []Point{
		{Value: "115792089237316195423570985008687907853269984665640564039457584007913129639935"},
		{Value: "1"},
	}
	summary := summarize(points)
	if summary.Highest == nil || *summary.Highest != points[0].Value {
		t.Fatalf("highest=%v", summary.Highest)
	}
	if summary.Total == nil ||
		*summary.Total != "115792089237316195423570985008687907853269984665640564039457584007913129639936" {
		t.Fatalf("total=%v", summary.Total)
	}
}

func TestPercentChangePreservesFractionalAndSignedValues(t *testing.T) {
	t.Parallel()
	if change := percentChange("0.125", "0.1"); change == nil || *change != "25" {
		t.Fatalf("fractional increase=%v", change)
	}
	if change := percentChange("1", "3"); change == nil || *change != "-66.666667" {
		t.Fatalf("signed decrease=%v", change)
	}
	if change := percentChange("1", "0"); change != nil {
		t.Fatalf("zero previous window change=%v", change)
	}
}

func TestOverviewPreviewExcludesBothIncompleteDays(t *testing.T) {
	start := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	until := start.AddDate(0, 0, 8)
	var hours []hourRow
	for cursor := start; cursor.Before(until); cursor = cursor.Add(time.Hour) {
		hours = append(hours, testHour(cursor, "0", 1, 0))
	}
	points := aggregateHours(hours, MetricTransactions, IntervalDay, until)
	if len(points) != 7 || !points[0].BucketStart.Equal(bucketStart(start.AddDate(0, 0, 1), IntervalDay)) || points[6].Value != "24" {
		t.Fatalf("complete preview days=%+v", points)
	}
}

func testHour(start time.Time, block string, numerator, denominator int64) hourRow {
	return hourRow{Start: start, FromBlock: block, ToBlock: block, Numerator: big.NewInt(numerator), Denominator: big.NewInt(denominator)}
}
