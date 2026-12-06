package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The topology map shows which clients connect to which models. It comes from
// a single query, so the edges always add up to the nodes they join.

// Cell is the set of numbers every node and edge of the map carries.
type Cell struct {
	Requests     int64 `json:"requests"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CostMicros   int64 `json:"cost_micros"`
	// Refused is every 4xx and Failed every 5xx, counted apart because one is
	// the configuration working and the other a fault.
	Refused int64 `json:"refused"`
	Failed  int64 `json:"failed"`
	// TTFTMedianMS is the median wait for the first token, so one very slow
	// request does not move it.
	TTFTMedianMS int64 `json:"ttft_median_ms"`
}

// cellSums adds up usage_events into a Cell, all but its median.
var cellSums = `count(*),
	COALESCE(sum(input_tokens), 0), COALESCE(sum(output_tokens), 0),
	COALESCE(sum(cost_micros), 0),
	` + countOutcome(OutcomeRefused) + `,
	` + countOutcome(OutcomeFailed)

// cellColumns aggregates usage_events into a Cell. cellTargets scans the same
// columns in the same order.
var cellColumns = cellSums + `,
	COALESCE(round(percentile_cont(0.5) WITHIN GROUP (ORDER BY ttft_ms)
	               FILTER (WHERE ttft_ms > 0)), 0)::bigint`

func cellTargets(c *Cell) []any {
	return append(sumTargets(c), &c.TTFTMedianMS)
}

// sumTargets scans the columns of cellSums.
func sumTargets(c *Cell) []any {
	return []any{
		&c.Requests, &c.InputTokens, &c.OutputTokens, &c.CostMicros,
		&c.Refused, &c.Failed,
	}
}

// cellTally adds up the rows of cellSums, each for one time to first token,
// into a Cell with its median.
type cellTally struct {
	Cell
	ttft valueCounts
}

func (t *cellTally) add(c Cell, ttftMS int64) {
	t.Requests += c.Requests
	t.InputTokens += c.InputTokens
	t.OutputTokens += c.OutputTokens
	t.CostMicros += c.CostMicros
	t.Refused += c.Refused
	t.Failed += c.Failed
	// A request with no first token, such as a refused one, has no wait.
	if ttftMS > 0 {
		if t.ttft == nil {
			t.ttft = valueCounts{}
		}
		t.ttft.add(ttftMS, c.Requests)
	}
}

// tallyOf is m's tally for k, added if there is none.
func tallyOf[K comparable](m map[K]*cellTally, k K) *cellTally {
	if m[k] == nil {
		m[k] = &cellTally{}
	}
	return m[k]
}

func (t *cellTally) cell() Cell {
	c := t.Cell
	c.TTFTMedianMS = t.ttft.percentile(0.5)
	return c
}

// Flow is the traffic between one client and one model: an edge of the map.
type Flow struct {
	// Client is empty for requests whose sender did not name itself.
	Client string `json:"client"`
	Alias  string `json:"alias"`
	Cell
}

// FlowReport is the whole map's arithmetic over one window.
type FlowReport struct {
	Total   Cell            `json:"total"`
	Clients map[string]Cell `json:"clients"`
	Models  map[string]Cell `json:"models"`
	Flows   []Flow          `json:"flows"`
}

// Flows aggregates one organisation's window for the map: the total, per
// client, per model and per pair. A holder keeps it to that person's keys.
//
// One pass counts each pair by time to first token. The coarser cells are
// added up from those, medians included, as the counts add up.
func (s *Store) Flows(ctx context.Context, orgID, holder string, from, to time.Time) (FlowReport, error) {
	rep := FlowReport{
		Clients: map[string]Cell{},
		Models:  map[string]Cell{},
		Flows:   []Flow{},
	}
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(client, ''), COALESCE(alias, ''), ttft_ms, `+cellSums+`
		FROM usage_events
		WHERE ts >= $1 AND ts < $2 AND org_id = $3 AND ($4 = '' OR user_id = $4)
		GROUP BY 1, 2, 3`,
		from, to, orgID, holder)
	if err != nil {
		return rep, err
	}
	var (
		total   cellTally
		clients = map[string]*cellTally{}
		models  = map[string]*cellTally{}
		pairs   = map[[2]string]*cellTally{}
		client  string
		alias   string
		ttft    int64
		c       Cell
	)
	_, err = pgx.ForEachRow(rows, append([]any{&client, &alias, &ttft}, sumTargets(&c)...),
		func() error {
			total.add(c, ttft)
			tallyOf(clients, client).add(c, ttft)
			tallyOf(models, alias).add(c, ttft)
			tallyOf(pairs, [2]string{client, alias}).add(c, ttft)
			return nil
		})
	if err != nil {
		return rep, err
	}
	rep.Total = total.cell()
	for k, t := range clients {
		rep.Clients[k] = t.cell()
	}
	for k, t := range models {
		rep.Models[k] = t.cell()
	}
	for _, pair := range slices.SortedFunc(maps.Keys(pairs), func(a, b [2]string) int {
		return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
	}) {
		rep.Flows = append(rep.Flows, Flow{Client: pair[0], Alias: pair[1], Cell: pairs[pair].cell()})
	}
	return rep, nil
}

// lastMinuteLookback is how far back LastMinute looks for requests that
// finished in the last minute. Longer requests are not counted.
const lastMinuteLookback = 15 * time.Minute

// LastMinute counts the requests that finished in the minute before now, one
// count per second, the last second first, so the map's live rate need not
// wait a minute to fill. A request counts when it finished, as in the live
// stream.
func (s *Store) LastMinute(ctx context.Context, orgID, holder string, now time.Time) ([]int64, error) {
	counts := make([]int64, 60)
	rows, err := s.pool.Query(ctx, `
		SELECT ago, count(*) FROM (
			SELECT floor(extract(epoch FROM
			         $1 - (ts + latency_ms * interval '1 millisecond')))::int AS ago
			FROM usage_events
			WHERE ts >= $2 AND org_id = $3 AND ($4 = '' OR user_id = $4)
		) finished
		WHERE ago < 60
		GROUP BY ago`,
		now, now.Add(-lastMinuteLookback), orgID, holder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ago int
		var n int64
		if err := rows.Scan(&ago, &n); err != nil {
			return nil, err
		}
		// Another replica's clock can be a little ahead.
		counts[max(ago, 0)] += n
	}
	return counts, rows.Err()
}
