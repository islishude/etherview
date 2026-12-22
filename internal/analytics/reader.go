package analytics

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const maxPoints = 500

type Reader struct {
	db dbaccess.Database
}

func NewReader(db dbaccess.Database) (*Reader, error) {
	if db == nil {
		return nil, errors.New("analytics reader requires a database")
	}
	return &Reader{db: db}, nil
}

type DetailRequest struct {
	ChainID  string
	Metric   Metric
	From     time.Time
	To       time.Time
	Interval Interval
	Now      time.Time
}

func (reader *Reader) Detail(ctx context.Context, request DetailRequest) (Series, error) {
	if !canonicalPositiveInteger(request.ChainID) {
		return Series{}, ErrInvalidInput
	}
	if _, ok := ParseMetric(string(request.Metric)); !ok {
		return Series{}, ErrInvalidInput
	}
	if _, ok := ParseInterval(string(request.Interval)); !ok {
		return Series{}, ErrInvalidInput
	}
	request.From, request.To = request.From.UTC(), request.To.UTC()
	if request.Now.IsZero() {
		request.Now = time.Now().UTC()
	} else {
		request.Now = request.Now.UTC()
	}
	if request.From.IsZero() || request.To.IsZero() || !request.From.Before(request.To) || request.To.After(request.Now.Add(time.Hour)) {
		return Series{}, ErrInvalidInput
	}
	interval, err := chooseInterval(request.From, request.To, request.Interval)
	if err != nil {
		return Series{}, err
	}
	chainNumeric := analyticsNumeric(request.ChainID)
	var snapshot Snapshot
	var coverage Coverage
	var hours []hourRow
	err = dbaccess.WithTransactionOptions(ctx, reader.db, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	}, func(queries *dbgen.Queries) error {
		snapshots, queryErr := readSnapshots(ctx, queries, chainNumeric, request.ChainID, []Metric{request.Metric})
		if queryErr != nil {
			return queryErr
		}
		var ok bool
		if snapshot, ok = snapshots[request.Metric]; !ok {
			return ErrPending
		}
		coverage, queryErr = readCoverage(ctx, queries, chainNumeric)
		if queryErr != nil {
			return queryErr
		}
		coverage.AvailableFrom = &snapshot.availableFrom
		coverage.AvailableTo = &snapshot.completedTo
		if request.From.Before(snapshot.availableFrom) {
			request.From = snapshot.availableFrom
		}
		if request.To.After(snapshot.completedTo) {
			request.To = snapshot.completedTo
		}
		// Only complete UTC buckets can be returned for any granularity.
		if first := bucketStart(request.From, interval); first.Before(request.From) {
			request.From = bucketEnd(first, interval)
		}
		request.To = bucketStart(request.To, interval)
		if !request.From.Before(request.To) {
			return PendingError{Coverage: coverage}
		}
		series, err := readHours(ctx, queries, chainNumeric, interval, []metricWindow{{request.Metric, request.From, request.To}})
		if err != nil {
			return err
		}
		hours = series[request.Metric]
		if len(hours) == 0 {
			return PendingError{Coverage: coverage}
		}
		return nil
	})
	if err != nil {
		return Series{}, err
	}
	points := aggregateHours(hours, request.Metric, interval, request.To)
	summary := summarize(points)
	if request.Metric.IsAverage() {
		total := new(accumulator)
		for _, row := range hours {
			total.add(row)
		}
		summary.Total, summary.Average = nil, total.value(request.Metric)
	}
	if len(points) > maxPoints {
		return Series{}, ErrCorruptData
	}
	return Series{
		Metric: request.Metric, Interval: interval, FromTime: request.From,
		ToTime: request.To, Points: points, Summary: summary,
		Snapshot: snapshot, Coverage: coverage,
	}, nil
}

func (reader *Reader) Overview(ctx context.Context, chainID string, now time.Time) (Overview, error) {
	if !canonicalPositiveInteger(chainID) {
		return Overview{}, ErrInvalidInput
	}
	if now.IsZero() {
		now = time.Now()
	}
	chain := analyticsNumeric(chainID)
	overview := Overview{GeneratedAt: now.UTC()}
	err := dbaccess.WithTransactionOptions(ctx, reader.db, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	}, func(q *dbgen.Queries) error {
		coverage, err := readCoverage(ctx, q, chain)
		if err != nil {
			return err
		}
		overview.Coverage = coverage
		overview.Pending = !coverage.Complete
		snapshots, err := readSnapshots(ctx, q, chain, chainID, metricOrder)
		if err != nil {
			return err
		}
		windows := make([]metricWindow, 0, len(metricOrder))
		for _, metric := range metricOrder {
			snapshot, ok := snapshots[metric]
			if !ok {
				overview.Pending = true
				continue
			}
			if snapshot.completedTo.After(overview.Snapshot.completedTo) {
				overview.Snapshot = snapshot
			}
			from := bucketStart(snapshot.completedTo, IntervalDay).AddDate(0, 0, -7)
			if from.Before(snapshot.availableFrom) {
				from = snapshot.availableFrom
			}
			windows = append(windows, metricWindow{metric, from, snapshot.completedTo})
		}
		series, err := readHours(ctx, q, chain, IntervalHour, windows)
		if err != nil {
			return err
		}
		for _, window := range windows {
			metric, from, until := window.metric, window.from, window.to
			hours := series[metric]
			if len(hours) == 0 {
				overview.Pending = true
				continue
			}
			currentFrom, previousFrom := until.Add(-24*time.Hour), until.Add(-48*time.Hour)
			preview := Preview{Metric: metric, ToTime: until, RuleVersion: snapshots[metric].RuleVersion}
			if !from.After(currentFrom) {
				preview.CurrentValue = aggregateWindow(hours, metric, currentFrom, until)
			}
			if !from.After(previousFrom) {
				preview.PreviousValue = aggregateWindow(hours, metric, previousFrom, currentFrom)
			}
			if preview.CurrentValue != nil && preview.PreviousValue != nil {
				preview.ChangePercent = percentChange(*preview.CurrentValue, *preview.PreviousValue)
			}
			preview.Points = aggregateHours(hours, metric, IntervalDay, until)
			overview.Metrics = append(overview.Metrics, preview)
		}
		if overview.Snapshot.completedTo.IsZero() {
			return ErrPending
		}
		return nil
	})
	return overview, err
}

type metricWindow struct {
	metric   Metric
	from, to time.Time
}

// readHours batches the selected series. Never fill a missing hour between
// two publications, even when every other metric has continuous coverage.
func readHours(ctx context.Context, q *dbgen.Queries, chain pgtype.Numeric, interval Interval, windows []metricWindow) (map[Metric][]hourRow, error) {
	params := dbgen.ListAnalyticsHoursParams{BucketInterval: string(interval), ChainID: chain}
	for _, w := range windows {
		params.Metrics = append(params.Metrics, string(w.metric))
		params.Starts = append(params.Starts, analyticsTime(w.from))
		params.Ends = append(params.Ends, analyticsTime(w.to))
	}
	rows, err := q.ListAnalyticsHours(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("query analytics hours: %w", err)
	}
	series := make(map[Metric][]hourRow, len(windows))
	counts := make(map[Metric]int64, len(windows))
	for _, r := range rows {
		numerator, nOK := new(big.Int).SetString(r.Numerator, 10)
		denominator, dOK := new(big.Int).SetString(r.Denominator, 10)
		if !r.BucketStart.Valid || !nOK || !dOK || numerator.Sign() < 0 || denominator.Sign() < 0 ||
			!canonicalPositiveIntegerOrZero(r.FromBlock) || !canonicalPositiveIntegerOrZero(r.ToBlock) {
			return nil, ErrCorruptData
		}
		m := Metric(r.Metric)
		series[m] = append(series[m], hourRow{r.BucketStart.Time.UTC(), r.FromBlock, r.ToBlock, numerator, denominator})
		counts[m] += r.SourceHours
	}
	for _, w := range windows {
		if counts[w.metric] != int64(w.to.Sub(w.from)/time.Hour) {
			delete(series, w.metric)
		}
	}
	return series, nil
}

type hourRow struct {
	Start                  time.Time
	FromBlock, ToBlock     string
	Numerator, Denominator *big.Int
}

type accumulator struct {
	from, to               string
	numerator, denominator big.Int
}

func (a *accumulator) add(hour hourRow) {
	if a.from == "" {
		a.from = hour.FromBlock
	}
	a.to = hour.ToBlock
	a.numerator.Add(&a.numerator, hour.Numerator)
	a.denominator.Add(&a.denominator, hour.Denominator)
}

func (a *accumulator) value(metric Metric) *string {
	if metric.IsAverage() {
		return fixedRatio(&a.numerator, &a.denominator)
	}
	return new(a.numerator.String())
}

func aggregateHours(hours []hourRow, metric Metric, interval Interval, until time.Time) []Point {
	type grouped struct {
		start time.Time
		value *accumulator
	}
	var groups []grouped
	for _, hour := range hours {
		start := bucketStart(hour.Start, interval)
		if len(groups) == 0 || !groups[len(groups)-1].start.Equal(start) {
			groups = append(groups, grouped{start: start, value: new(accumulator)})
		}
		groups[len(groups)-1].value.add(hour)
	}
	points := make([]Point, 0, len(groups))
	for _, group := range groups {
		end := bucketEnd(group.start, interval)
		if group.start.Before(hours[0].Start) || end.After(until) {
			continue
		}
		value := group.value.value(metric)
		if value == nil {
			continue
		}
		points = append(points, Point{
			BucketStart: group.start, BucketEnd: end, Value: *value,
			FromBlock: group.value.from, ToBlock: group.value.to,
		})
	}
	return points
}

func aggregateWindow(hours []hourRow, metric Metric, from, to time.Time) *string {
	aggregate := new(accumulator)
	for _, hour := range hours {
		if !hour.Start.Before(from) && hour.Start.Before(to) {
			aggregate.add(hour)
		}
	}
	if aggregate.from == "" {
		return nil
	}
	return aggregate.value(metric)
}

func summarize(points []Point) Summary {
	if len(points) == 0 {
		return Summary{}
	}
	total := new(big.Rat)
	var highest, lowest *big.Rat
	for _, point := range points {
		value, ok := new(big.Rat).SetString(point.Value)
		if !ok {
			continue
		}
		total.Add(total, value)
		if highest == nil || value.Cmp(highest) > 0 {
			highest = new(big.Rat).Set(value)
		}
		if lowest == nil || value.Cmp(lowest) < 0 {
			lowest = new(big.Rat).Set(value)
		}
	}
	current := points[len(points)-1].Value
	summary := Summary{Current: &current}
	if highest != nil {
		value := ratString(highest)
		summary.Highest = &value
	}
	if lowest != nil {
		value := ratString(lowest)
		summary.Lowest = &value
	}
	totalValue := ratString(total)
	summary.Total = &totalValue
	average := new(big.Rat).Quo(total, big.NewRat(int64(len(points)), 1))
	averageValue := ratString(average)
	summary.Average = &averageValue
	return summary
}

func ratString(value *big.Rat) string {
	result := value.FloatString(18)
	for len(result) > 1 && result[len(result)-1] == '0' {
		result = result[:len(result)-1]
	}
	if result[len(result)-1] == '.' {
		result = result[:len(result)-1]
	}
	return result
}

func chooseInterval(from, to time.Time, requested Interval) (Interval, error) {
	fits := func(interval Interval) bool {
		count := 0
		for cursor := bucketStart(from, interval); cursor.Before(to); cursor = bucketEnd(cursor, interval) {
			count++
			if count > maxPoints {
				return false
			}
		}
		return true
	}
	if requested != IntervalAuto {
		if !fits(requested) {
			return "", ErrInvalidInput
		}
		return requested, nil
	}
	for _, interval := range []Interval{IntervalHour, IntervalDay, IntervalWeek, IntervalMonth} {
		if fits(interval) {
			return interval, nil
		}
	}
	return "", ErrInvalidInput
}

func bucketStart(value time.Time, interval Interval) time.Time {
	value = value.UTC()
	switch interval {
	case IntervalHour:
		return value.Truncate(time.Hour)
	case IntervalDay:
		return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
	case IntervalWeek:
		day := time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
		offset := (int(day.Weekday()) + 6) % 7
		return day.AddDate(0, 0, -offset)
	case IntervalMonth:
		return time.Date(value.Year(), value.Month(), 1, 0, 0, 0, 0, time.UTC)
	default:
		return value
	}
}

func bucketEnd(value time.Time, interval Interval) time.Time {
	switch interval {
	case IntervalHour:
		return value.Add(time.Hour)
	case IntervalDay:
		return value.AddDate(0, 0, 1)
	case IntervalWeek:
		return value.AddDate(0, 0, 7)
	case IntervalMonth:
		return value.AddDate(0, 1, 0)
	default:
		return value
	}
}

func readSnapshots(ctx context.Context, q *dbgen.Queries, chain pgtype.Numeric, chainID string, metrics []Metric) (map[Metric]Snapshot, error) {
	names := make([]string, len(metrics))
	for i, m := range metrics {
		names[i] = string(m)
	}
	rows, err := q.ListAnalyticsSnapshots(ctx, chain, names)
	if err != nil {
		return nil, fmt.Errorf("read analytics snapshots: %w", err)
	}
	snapshots := make(map[Metric]Snapshot, len(rows))
	for _, r := range rows {
		if len(r.BlockHash) != 32 || !canonicalPositiveIntegerOrZero(r.BlockNumber) || !r.CompletedTo.Valid || !r.AvailableFrom.Valid {
			return nil, ErrCorruptData
		}
		snapshots[Metric(r.Metric)] = Snapshot{RuleVersion: r.RuleVersion, ChainID: chainID, BlockNumber: r.BlockNumber, BlockHash: "0x" + hex.EncodeToString(r.BlockHash), completedTo: r.CompletedTo.Time.UTC(), availableFrom: r.AvailableFrom.Time.UTC()}
	}
	return snapshots, nil
}

func readCoverage(ctx context.Context, queries *dbgen.Queries, chainNumeric pgtype.Numeric) (Coverage, error) {
	row, err := queries.GetAnalyticsCoverage(ctx, chainNumeric)
	if err != nil {
		return Coverage{}, fmt.Errorf("read analytics coverage: %w", err)
	}
	coverage := Coverage{Complete: row.Complete, DirtyHours: row.DirtyHours, Progress: row.Progress}
	if row.AvailableFrom.Valid {
		value := row.AvailableFrom.Time.UTC()
		coverage.AvailableFrom = &value
	}
	if row.AvailableTo.Valid {
		value := row.AvailableTo.Time.UTC()
		coverage.AvailableTo = &value
	}
	return coverage, nil
}

func analyticsNumeric(value string) pgtype.Numeric {
	integer, _ := new(big.Int).SetString(value, 10)
	return pgtype.Numeric{Int: integer, Valid: true}
}

func analyticsTime(value time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: value.UTC(), Valid: true}
}

func canonicalPositiveInteger(value string) bool {
	return value != "0" && canonicalPositiveIntegerOrZero(value)
}

func canonicalPositiveIntegerOrZero(value string) bool {
	return len(value) <= 78 && decimal.Canonical(value)
}
