package usage

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// The usage log is billed from, so these tests cover what happens when it
// cannot write. A database that is down must not stop inference, so events
// are dropped, but only when the buffer is full, and counted. An accepted
// event was already charged, so the shutdown drain still writes it.

// recorded is a Writer that keeps what it was given.
type recorded struct {
	mu     sync.Mutex
	events []store.Event
	// fail, while set, is returned instead of writing.
	fail error
	// block, while non-nil, holds a write until it is closed.
	block chan struct{}
	calls int
}

func (r *recorded) WriteEvents(_ context.Context, events []store.Event) error {
	r.mu.Lock()
	block, fail := r.block, r.fail
	r.calls++
	r.mu.Unlock()

	if block != nil {
		<-block
	}
	if fail != nil {
		return fail
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, events...)
	return nil
}

func (r *recorded) seen() []store.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]store.Event(nil), r.events...)
}

func (r *recorded) batches() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// run starts a recorder and returns it with a function that stops it and waits
// for the drain.
func run(t *testing.T, w Writer, opts Options) (*Recorder, func()) {
	t.Helper()
	r := NewRecorder(w, opts, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	go r.Run(ctx)
	stop := sync.OnceFunc(func() {
		cancel()
		r.Wait()
	})
	t.Cleanup(stop)
	return r, stop
}

func event(id string) store.Event {
	return store.Event{OrgID: "org_1", Alias: id, InputTokens: 1}
}

func TestEverythingAcceptedBeforeShutdownIsStillWritten(t *testing.T) {
	// These were already charged, so dropping them would bill for requests the
	// usage report does not show.
	w := &recorded{}
	// Only the drain can write them.
	r, stop := run(t, w, Options{FlushInterval: time.Hour, BatchSize: 1000})

	for i := range 200 {
		r.Record(event(string(rune('a' + i%26))))
	}
	stop()

	if got := len(w.seen()); got != 200 {
		t.Errorf("wrote %d events, want all 200 that were accepted", got)
	}
	if got := r.Written(); got != 200 {
		t.Errorf("Written = %d, want 200", got)
	}
	if got := r.Dropped(); got != 0 {
		t.Errorf("Dropped = %d, want none: nothing here was refused", got)
	}
}

func TestTheDrainKeepsWritingAfterTheRequestContextIsGone(t *testing.T) {
	// The drain needs its own context: on the cancelled one every write fails.
	// It is checked during the write, because Run cancels the drain context on
	// its way out.
	w := &contextWriter{}
	r, stop := run(t, w, Options{FlushInterval: time.Hour})
	r.Record(event("a"))
	stop()

	wrote, deadline, err := w.atWrite()
	if !wrote {
		t.Fatal("the drain never wrote anything")
	}
	if err != nil {
		t.Errorf("the drain wrote on an already-cancelled context: %v", err)
	}
	if !deadline {
		t.Error("the drain has no deadline; a database that hangs would hang shutdown")
	}
}

// contextWriter records the state of a write's context at the time of the
// write.
type contextWriter struct {
	mu       sync.Mutex
	err      error
	deadline bool
	wrote    bool
}

func (c *contextWriter) WriteEvents(ctx context.Context, _ []store.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = ctx.Err()
	_, c.deadline = ctx.Deadline()
	c.wrote = true
	return nil
}

func (c *contextWriter) atWrite() (wrote, deadline bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wrote, c.deadline, c.err
}

func TestAFullBufferDropsAndCountsRatherThanBlockingInference(t *testing.T) {
	// A small buffer and a wedged writer. Record runs at the end of a
	// completion, so it must not block longer than BlockFor.
	synctest.Test(t, func(t *testing.T) {
		w := &recorded{block: make(chan struct{})}
		defer close(w.block)

		const blockFor = 20 * time.Millisecond
		r, _ := run(t, w, Options{
			Buffer: 2, BatchSize: 1, FlushInterval: time.Millisecond, BlockFor: blockFor,
		})

		// Let the loop pick one up and wedge on it, so the buffer is what fills.
		r.Record(event("a"))
		synctest.Wait()

		start := time.Now()
		for range 20 {
			r.Record(event("b"))
		}
		elapsed := time.Since(start)

		if r.Dropped() == 0 {
			t.Error("a wedged database and a full buffer dropped nothing; Record blocked instead")
		}
		if limit := 20 * blockFor; elapsed > limit {
			t.Errorf("twenty records took %v, want at most %v", elapsed, limit)
		}
	})
}

// hangWriter is a connection that stopped answering: a write ends only with its
// context.
type hangWriter struct{}

func (hangWriter) WriteEvents(ctx context.Context, _ []store.Event) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestAWriteUnderWayWhenShutdownStartsIsFinished(t *testing.T) {
	// Its events were charged. Cancelling the write would abort it, and the
	// drain would never see them again.
	synctest.Test(t, func(t *testing.T) {
		w := &abortableWriter{release: make(chan struct{})}
		r, stop := run(t, w, Options{BatchSize: 1, FlushInterval: time.Hour})
		r.Record(event("a"))
		synctest.Wait() // the write is under way

		go stop()
		synctest.Wait() // shutdown has begun
		close(w.release)
		stop()

		if got := r.Written(); got != 1 {
			t.Errorf("Written = %d, want the event whose write was under way", got)
		}
		if got := r.Dropped(); got != 0 {
			t.Errorf("Dropped = %d, want none", got)
		}
	})
}

// abortableWriter holds a write until it is released, and gives it up when
// its context ends, as a database driver does.
type abortableWriter struct{ release chan struct{} }

func (a *abortableWriter) WriteEvents(ctx context.Context, _ []store.Event) error {
	select {
	case <-a.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestAHungWriteIsGivenUpAfterWriteTimeout(t *testing.T) {
	// Without a bound, one hung connection stops the only writer.
	synctest.Test(t, func(t *testing.T) {
		const timeout = 20 * time.Millisecond
		r, _ := run(t, hangWriter{}, Options{
			BatchSize: 1, FlushInterval: time.Millisecond, WriteTimeout: timeout,
		})
		r.Record(event("a"))

		time.Sleep(timeout)
		synctest.Wait()
		if got := r.Dropped(); got != 1 {
			t.Errorf("Dropped = %d, want the 1 event whose write hung", got)
		}
	})
}

func TestAFullBufferDropsAtOnceWhileWritesAreFailing(t *testing.T) {
	// While writes fail, waiting BlockFor for space would only add latency.
	synctest.Test(t, func(t *testing.T) {
		w := &recorded{fail: errors.New("connection refused")}
		r, _ := run(t, w, Options{
			Buffer: 1, BatchSize: 1, FlushInterval: time.Millisecond, BlockFor: time.Minute,
		})

		r.Record(event("a"))
		synctest.Wait()

		// Wedge the writer on the next event, so the one after fills the buffer.
		block := make(chan struct{})
		defer close(block)
		w.mu.Lock()
		w.block = block
		w.mu.Unlock()
		r.Record(event("b"))
		synctest.Wait()
		r.Record(event("c"))

		start := time.Now()
		r.Record(event("d"))
		if elapsed := time.Since(start); elapsed > 0 {
			t.Errorf("Record waited %v for space while writes were failing, want no wait", elapsed)
		}
		if got := r.Dropped(); got != 2 {
			t.Errorf("Dropped = %d, want the failed batch and the event that found no room", got)
		}
	})
}

func TestAnEventIsNeverDroppedWhileThereIsRoomForIt(t *testing.T) {
	// A writer that keeps up must not drop anything.
	w := &recorded{}
	r, stop := run(t, w, Options{Buffer: 4096, BatchSize: 64, FlushInterval: time.Millisecond})

	for range 2000 {
		r.Record(event("a"))
	}
	stop()

	if got := r.Dropped(); got != 0 {
		t.Errorf("Dropped = %d, want none", got)
	}
	if got := len(w.seen()); got != 2000 {
		t.Errorf("wrote %d events, want 2000", got)
	}
}

func TestAFailedWriteIsCountedAsLostAndNotAsWritten(t *testing.T) {
	// A refused batch is not retried, so it counts as dropped.
	w := &recorded{fail: errors.New("connection refused")}
	r, stop := run(t, w, Options{FlushInterval: time.Millisecond, BatchSize: 10})

	for range 30 {
		r.Record(event("a"))
	}
	stop()

	if got := r.Written(); got != 0 {
		t.Errorf("Written = %d, want 0: every write failed", got)
	}
	if got := r.Dropped(); got != 30 {
		t.Errorf("Dropped = %d, want 30: a refused batch is lost data", got)
	}
}

func TestAFullBatchIsWrittenWithoutWaitingForTheTimer(t *testing.T) {
	// Otherwise a busy gateway would lag a flush interval per batch.
	synctest.Test(t, func(t *testing.T) {
		w := &recorded{}
		r, _ := run(t, w, Options{BatchSize: 10, FlushInterval: time.Hour})

		for range 50 {
			r.Record(event("a"))
		}

		synctest.Wait()
		if got := len(w.seen()); got != 50 {
			t.Fatalf("wrote %d events without the timer firing, want 50", got)
		}
		// Five batches of ten, not fifty writes of one.
		if got := w.batches(); got != 5 {
			t.Errorf("made %d round trips for 50 events at a batch size of 10, want 5", got)
		}
	})
}

func TestAPartialBatchIsWrittenWhenTheTimerFires(t *testing.T) {
	// A quiet deployment's events must not wait in a half-full batch.
	synctest.Test(t, func(t *testing.T) {
		const interval = 5 * time.Millisecond
		w := &recorded{}
		r, _ := run(t, w, Options{BatchSize: 1000, FlushInterval: interval})
		r.Record(event("a"))

		synctest.Wait()
		if got := len(w.seen()); got != 0 {
			t.Fatalf("wrote %d events before the timer fired, want none", got)
		}
		time.Sleep(interval)
		synctest.Wait()
		if got := len(w.seen()); got != 1 {
			t.Errorf("wrote %d events, want the one that was waiting", got)
		}
	})
}

func TestAnIdleRecorderMakesNoRoundTrips(t *testing.T) {
	// The ticker fires on an idle deployment too: write no empty batches.
	synctest.Test(t, func(t *testing.T) {
		w := &recorded{}
		_, stop := run(t, w, Options{FlushInterval: time.Millisecond})
		time.Sleep(50 * time.Millisecond)
		stop()

		if got := w.batches(); got != 0 {
			t.Errorf("made %d round trips with nothing to write, want none", got)
		}
	})
}

func TestTheDefaultsAreTheOnesTheCommentsPromise(t *testing.T) {
	// The defaults: the buffer is all that stands between a slow database and
	// lost billing data.
	var o Options
	o.setDefaults()

	if o.Buffer != 8192 {
		t.Errorf("Buffer = %d, want 8192", o.Buffer)
	}
	if o.BatchSize != 256 {
		t.Errorf("BatchSize = %d, want 256", o.BatchSize)
	}
	if o.FlushInterval != 250*time.Millisecond {
		t.Errorf("FlushInterval = %v, want 250ms", o.FlushInterval)
	}
	if o.BlockFor != 100*time.Millisecond {
		t.Errorf("BlockFor = %v, want 100ms", o.BlockFor)
	}
	if o.WriteTimeout != 10*time.Second {
		t.Errorf("WriteTimeout = %v, want 10s", o.WriteTimeout)
	}
	set := Options{
		Buffer: 1, BatchSize: 2, FlushInterval: time.Second, BlockFor: time.Minute,
		WriteTimeout: time.Hour,
	}
	was := set
	set.setDefaults()
	if set != was {
		t.Errorf("setDefaults changed %+v to %+v", was, set)
	}
}

func TestWaitReturnsOnlyOnceEverythingIsWritten(t *testing.T) {
	// The server calls Wait on shutdown, so it must not return mid-drain.
	w := &recorded{}
	r, stop := run(t, w, Options{FlushInterval: time.Hour, BatchSize: 1000})
	for range 500 {
		r.Record(event("a"))
	}
	stop()

	// No polling: everything must be written by the time Wait returns.
	if got := len(w.seen()); got != 500 {
		t.Errorf("Wait returned with %d of 500 events written", got)
	}
}

// Anyone can send requests the gateway refuses, and each is recorded. Their
// events must not crowd out what an organisation pays for.
func TestABilledEventIsNotCrowdedOutByOthers(t *testing.T) {
	w := &recorded{block: make(chan struct{})}
	r, stop := run(t, w, Options{
		Buffer: 4, BatchSize: 1, BlockFor: time.Millisecond,
		FlushInterval: time.Hour,
	})

	// The first is taken by the writer and held; the rest fill the buffer.
	for range 20 {
		r.Record(event("refused"))
	}
	r.Record(store.Event{
		OrgID: "org_1", Alias: "billed",
		Bills: []policy.BillLine{{CreditMicros: 1}},
	})
	close(w.block)
	stop()

	seen := w.seen()
	if len(seen) < 2 || seen[1].Alias != "billed" {
		t.Errorf("written = %v, want the billed event right after the one in flight", seen)
	}
}

func TestFailingLastsUntilAWriteSucceeds(t *testing.T) {
	// The gateway refuses billed calls while this is set, and serves them
	// again on the next write that lands.
	synctest.Test(t, func(t *testing.T) {
		w := &recorded{fail: errors.New("connection refused")}
		r, _ := run(t, w, Options{FlushInterval: time.Millisecond})

		r.Record(event("a"))
		time.Sleep(10 * time.Millisecond)
		synctest.Wait()
		if !r.Failing() {
			t.Fatal("Failing = false after a write failed")
		}

		w.mu.Lock()
		w.fail = nil
		w.mu.Unlock()
		r.Record(event("b"))
		time.Sleep(10 * time.Millisecond)
		synctest.Wait()
		if r.Failing() {
			t.Error("Failing = true after a write succeeded")
		}
	})
}
