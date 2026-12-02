package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
)

// An endpoint filter asks a service where the sensitive text is, and the
// gateway replaces or refuses it. The service speaks the shape of Presidio's
// POST /analyze, so Presidio's analyzer works as it is, and a service of the
// organisation's own needs only that much of it.
//
// The service answers with offsets, never with text. So it cannot drop or
// garble a segment, and its answer stays small however long the request is.

const (
	// endpointTimeout is shorter than a model filter's: nothing is generated.
	// It still allows a long agent history through a model that tags names.
	endpointTimeout = 30 * time.Second
	// maxEndpointResponseBytes bounds the findings. Each is a few dozen bytes.
	maxEndpointResponseBytes = 8 << 20
)

// analyzeRequest is the part of Presidio's AnalyzeRequest the gateway sends.
// text is always an array, so the answer is always one list per segment.
type analyzeRequest struct {
	Text           []string `json:"text"`
	Language       string   `json:"language"`
	Entities       []string `json:"entities,omitempty"`
	ScoreThreshold float64  `json:"score_threshold,omitempty"`
	CorrelationID  string   `json:"correlation_id,omitempty"`
}

// finding is one of Presidio's RecognizerResults. Start and end count Unicode
// code points, as Python's string indices do. They are pointers, so a missing
// one is told from 0.
type finding struct {
	EntityType string  `json:"entity_type"`
	Start      *int    `json:"start"`
	End        *int    `json:"end"`
	Score      float64 `json:"score"`
}

// EntityHit is how often one type was found, for a check or a try to show.
type EntityHit struct {
	Type    string `json:"type"`
	Count   int    `json:"count"`
	Refused bool   `json:"refused,omitempty"`
}

// endpointProblem says why an endpoint filter cannot run, or "".
func endpointProblem(f policy.Filter) string {
	switch {
	case f.Mode != policy.FilterModeEndpoint:
		return ""
	case f.Endpoint == nil:
		return "it has no endpoint to call"
	case f.Locked:
		return "its endpoint is in a private network, and " + policy.LockedMessage(f.OrgName)
	case f.HasAPIKey && f.APIKey == "":
		return "its stored credential cannot be decrypted; set it again"
	}
	return ""
}

// runEndpoint asks the filter's endpoint about the segments and applies what it
// found: the first refusing type refuses the request, and every other finding
// is replaced with its type, such as <PERSON>.
func (s *Server) runEndpoint(ctx context.Context, f policy.Filter, texts []string,
) ([]string, []EntityHit, error) {
	if why := endpointProblem(f); why != "" {
		return nil, nil, errors.New(why)
	}
	e := *f.Endpoint
	// Blank segments are not sent: there is nothing in them to find, and some
	// analyzers refuse an empty text.
	var sent []int
	for i, t := range texts {
		if strings.TrimSpace(t) != "" {
			sent = append(sent, i)
		}
	}
	if len(sent) == 0 {
		return slices.Clone(texts), nil, nil
	}
	in := analyzeRequest{
		Language: e.Language, Entities: e.Entities, ScoreThreshold: e.ScoreThreshold,
		CorrelationID: httpx.RequestID(ctx),
	}
	for _, i := range sent {
		in.Text = append(in.Text, texts[i])
	}
	found, err := s.analyze(ctx, f, in)
	if err != nil {
		return nil, nil, err
	}
	if len(found) != len(sent) {
		return nil, nil, fmt.Errorf("the endpoint answered %d lists of findings for %d texts",
			len(found), len(sent))
	}

	// Every finding is counted before any is merged or replaced, so a refusing
	// type is not lost inside a surer finding that overlaps it.
	spans := make([][]span, len(found))
	counts := map[string]int{}
	for k, list := range found {
		text := texts[sent[k]]
		if spans[k], err = findingSpans(text, list, e.ScoreThreshold); err != nil {
			return nil, nil, err
		}
		for _, sp := range spans[k] {
			counts[sp.typ]++
		}
	}
	hits := entityHits(counts, e.Refuse)
	var refused []string
	for _, h := range hits {
		if h.Refused {
			refused = append(refused, h.Type)
		}
	}
	if len(refused) > 0 {
		return nil, hits, &filterRefusedError{
			reason: sanitizeReason("it found " + strings.Join(refused, ", ")),
		}
	}
	out := slices.Clone(texts)
	for k, i := range sent {
		out[i] = redact(texts[i], spans[k])
	}
	return out, hits, nil
}

// analyze makes the call. Its errors name no address and quote no answer: they
// reach the developer whose request was refused.
func (s *Server) analyze(ctx context.Context, f policy.Filter, in analyzeRequest) ([][]finding, error) {
	payload, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, endpointTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.Endpoint.URL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	setCredential(req.Header, f.Endpoint.AuthHeader, f.APIKey)
	resp, err := s.clientFor(f.Limited).Do(req)
	if err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return nil, fmt.Errorf("its endpoint did not answer within %s", endpointTimeout)
		case ctx.Err() != nil:
			return nil, ctx.Err() // the client hung up
		}
		s.log.Warn("an endpoint filter could not reach its endpoint",
			"org", f.OrgID, "filter", f.Alias, "error", err)
		return nil, errors.New("its endpoint could not be reached")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("its endpoint answered %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxEndpointResponseBytes+1))
	if err != nil {
		return nil, errors.New("its endpoint's answer was cut off")
	}
	if len(raw) > maxEndpointResponseBytes {
		return nil, fmt.Errorf("its endpoint's answer is over %d MB", maxEndpointResponseBytes>>20)
	}
	var found [][]finding
	if err := json.Unmarshal(raw, &found); err != nil {
		return nil, errors.New("its endpoint did not answer with a list of findings for each " +
			"text, as Presidio's /analyze does")
	}
	return found, nil
}

// span is one finding in a segment, in bytes.
type span struct {
	start, end int
	typ        string
	score      float64
}

// findingSpans turns one segment's findings into byte ranges, and drops those
// under the threshold. They may overlap. A finding that does not fit the segment fails the
// filter: it was found in some other text, or counted another way.
func findingSpans(text string, list []finding, threshold float64) ([]span, error) {
	if len(list) == 0 {
		return nil, nil
	}
	// at[i] is where code point i starts; the last entry is the end.
	at := make([]int, 0, len(text)+1)
	for i := range text {
		at = append(at, i)
	}
	at = append(at, len(text))
	points := len(at) - 1

	out := make([]span, 0, len(list))
	for _, f := range list {
		switch {
		case !policy.ValidEntityType(f.EntityType):
			return nil, fmt.Errorf("its endpoint found an entity type the gateway cannot "+
				"name: %q", shorten(f.EntityType, 40))
		case f.Start == nil || f.End == nil:
			return nil, errors.New("its endpoint sent a finding without a start or an end")
		case *f.Start < 0 || *f.End > points || *f.Start >= *f.End:
			return nil, fmt.Errorf("its endpoint found %s at %d to %d, outside a text of %d "+
				"characters", f.EntityType, *f.Start, *f.End, points)
		case f.Score < threshold:
			continue
		}
		out = append(out, span{start: at[*f.Start], end: at[*f.End], typ: f.EntityType, score: f.Score})
	}
	return out, nil
}

// mergeSpans joins overlapping findings into one, named by the surest, so no
// part of either is left and no replacement lands inside another.
func mergeSpans(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	var out []span
	for _, sp := range spans {
		if n := len(out); n > 0 && sp.start < out[n-1].end {
			last := &out[n-1]
			last.end = max(last.end, sp.end)
			if sp.score > last.score {
				last.typ, last.score = sp.typ, sp.score
			}
			continue
		}
		out = append(out, sp)
	}
	return out
}

// redact replaces each span with its type, as Presidio's anonymizer does by
// default.
func redact(text string, spans []span) string {
	if len(spans) == 0 {
		return text
	}
	spans = mergeSpans(spans)
	var b strings.Builder
	prev := 0
	for _, sp := range spans {
		b.WriteString(text[prev:sp.start])
		b.WriteByte('<')
		b.WriteString(sp.typ)
		b.WriteByte('>')
		prev = sp.end
	}
	b.WriteString(text[prev:])
	return b.String()
}

// entityHits lists the types found, refusing ones first, then by name.
func entityHits(counts map[string]int, refuse []string) []EntityHit {
	out := make([]EntityHit, 0, len(counts))
	for typ, n := range counts {
		out = append(out, EntityHit{Type: typ, Count: n, Refused: slices.Contains(refuse, typ)})
	}
	slices.SortFunc(out, func(a, b EntityHit) int {
		if a.Refused != b.Refused {
			if a.Refused {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Type, b.Type)
	})
	return out
}
