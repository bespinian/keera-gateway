package store

import (
	"math/rand/v2"
	"testing"
)

// The reports read percentiles from counted values. They must be what
// percentile_cont gives for the same rows.
func TestPercentilesFromCountsMatchPostgres(t *testing.T) {
	st, ctx := db(t)
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		values := make([]int32, 1+rnd.IntN(500))
		for i := range values {
			values[i] = rnd.Int32N(3000)
		}
		counts, err := st.valueCountsOf(ctx,
			`SELECT v, count(*) FROM unnest($1::int[]) AS v GROUP BY v`, values)
		if err != nil {
			t.Fatalf("valueCountsOf: %v", err)
		}
		for _, p := range []float64{0.5, 0.95, 0.99} {
			var want int64
			if err := st.pool.QueryRow(ctx, `SELECT round(percentile_cont($2)
				WITHIN GROUP (ORDER BY v))::bigint FROM unnest($1::int[]) AS v`,
				values, p).Scan(&want); err != nil {
				t.Fatalf("percentile_cont: %v", err)
			}
			if got := counts.percentile(p); got != want {
				t.Fatalf("percentile(%v) of %d values = %d, Postgres says %d",
					p, len(values), got, want)
			}
		}
	}
}
