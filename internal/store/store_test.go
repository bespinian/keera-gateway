package store

import (
	"errors"
	"sync/atomic"
	"testing"
)

func TestTogetherRunsEveryQueryAndReturnsAnError(t *testing.T) {
	for _, slots := range []int{0, 1, 8} {
		s := &Store{reportSlots: make(chan struct{}, slots)}
		var ran atomic.Int32
		failed := errors.New("failed")
		queries := make([]func() error, 6)
		for i := range queries {
			queries[i] = func() error {
				ran.Add(1)
				if i == 3 {
					return failed
				}
				return nil
			}
		}
		if err := s.together(queries...); !errors.Is(err, failed) {
			t.Errorf("%d slots: err = %v, want %v", slots, err, failed)
		}
		if n := ran.Load(); n != 6 {
			t.Errorf("%d slots: %d queries ran, want 6", slots, n)
		}
		// Every slot taken is given back.
		if n := len(s.reportSlots); n != 0 {
			t.Errorf("%d slots: %d still held", slots, n)
		}
	}
}
