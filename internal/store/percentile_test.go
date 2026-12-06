package store

import "testing"

func TestPercentilesFromCountsAreThoseOfTheValues(t *testing.T) {
	counts := func(values ...int64) valueCounts {
		c := valueCounts{}
		for _, v := range values {
			c.add(v, 1)
		}
		return c
	}
	for _, tc := range []struct {
		name   string
		counts valueCounts
		p      float64
		want   int64
	}{
		{"nothing counted", valueCounts{}, 0.5, 0},
		{"one value", counts(400), 0.95, 400},
		{"between two values, half to even", counts(1, 2, 3, 4), 0.5, 2},
		{"between two values, nearer the upper", counts(1, 2, 3, 4), 0.95, 4},
		{"a value counted many times", valueCounts{10: 98, 1000: 2}, 0.5, 10},
		{"the top of a long tail", valueCounts{10: 98, 1000: 2}, 0.99, 1000},
	} {
		if got := tc.counts.percentile(tc.p); got != tc.want {
			t.Errorf("%s: percentile(%v) = %d, want %d", tc.name, tc.p, got, tc.want)
		}
	}
}
