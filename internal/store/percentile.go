package store

import (
	"context"
	"maps"
	"math"
	"slices"
)

// valueCounts is how often each value of a column occurs, such as each time
// to first token in milliseconds.
//
// Percentiles are read from it rather than with percentile_cont. That sorts
// every row of the window and spills to disk over a busy organisation's week;
// the database counts the values in a hash instead, which is several times
// faster. The values are whole milliseconds, so there are few of them, and
// the percentiles are the same.
type valueCounts map[int64]int64

// add counts n more of v.
func (c valueCounts) add(v, n int64) { c[v] += n }

// percentile is what round(percentile_cont(p)) gives for the counted values:
// between the two values around position p, rounded half to even. With no
// values it is 0, as the reports COALESCE it.
func (c valueCounts) percentile(p float64) int64 {
	var total int64
	for _, n := range c {
		total += n
	}
	if total == 0 {
		return 0
	}
	values := slices.Sorted(maps.Keys(c))
	// at is the value at a position of the sorted rows, counting from 0.
	at := func(pos int64) float64 {
		var seen int64
		for _, v := range values {
			seen += c[v]
			if seen > pos {
				return float64(v)
			}
		}
		return float64(values[len(values)-1])
	}
	pos := p * float64(total-1)
	lo, hi := math.Floor(pos), math.Ceil(pos)
	low := at(int64(lo))
	if hi == lo {
		return int64(math.RoundToEven(low))
	}
	return int64(math.RoundToEven(low + (at(int64(hi))-low)*(pos-lo)))
}

// valueCountsOf runs a query whose rows are a value and how often it occurs.
func (s *Store) valueCountsOf(ctx context.Context, sql string, args ...any) (valueCounts, error) {
	c := valueCounts{}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var v, n int64
		if err := rows.Scan(&v, &n); err != nil {
			return c, err
		}
		c.add(v, n)
	}
	return c, rows.Err()
}
