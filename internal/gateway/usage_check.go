package gateway

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
)

// A provider can change how it reports usage without notice. Decoding reads a
// missing field as 0 and skips one it does not know, so a renamed output count
// would bill every answer's output as free. These checks catch such a change
// on the first request on the deployment's key:
//
//   - a field every record carries is missing;
//   - a field nobody told the gateway about is there;
//   - the numbers cannot be right for what was sent and passed on;
//   - the stated total is more than the parts the gateway bills.
//
// None of them changes the bill. A format change is rare and costs little
// before someone reacts to the alert. Each failure is logged with the raw
// record and the request's ids, so the usage rows it affected can be
// corrected by hand and what was lost billed after all.

// usageFields is a usage record's shape: the fields it must carry and the
// others it may. A nested field is "parent.child".
type usageFields struct {
	required []string
	known    []string
}

var (
	chatUsageFields = usageFields{
		required: []string{"prompt_tokens", "completion_tokens"},
		known: []string{
			"total_tokens",
			"prompt_tokens_details", "prompt_tokens_details.cached_tokens",
			"prompt_tokens_details.cache_write_tokens", "prompt_tokens_details.audio_tokens",
			"completion_tokens_details", "completion_tokens_details.reasoning_tokens",
			"completion_tokens_details.audio_tokens",
			"completion_tokens_details.accepted_prediction_tokens",
			"completion_tokens_details.rejected_prediction_tokens",
		},
	}
	embeddingUsageFields = usageFields{
		required: []string{"prompt_tokens"},
		known:    []string{"total_tokens", "completion_tokens"},
	}
	anthropicUsageFields = usageFields{
		required: []string{"input_tokens", "output_tokens"},
		known: []string{
			"cache_creation_input_tokens", "cache_read_input_tokens",
			"cache_creation", "cache_creation.ephemeral_5m_input_tokens",
			"cache_creation.ephemeral_1h_input_tokens",
			"server_tool_use", "server_tool_use.web_search_requests",
			"server_tool_use.web_fetch_requests",
			// Part of output_tokens, not on top of it: a recorded answer
			// reports 165 output tokens with 49 of them thinking.
			"output_tokens_details", "output_tokens_details.thinking_tokens",
			"service_tier", "inference_geo", "speed",
		},
	}
	responsesUsageFields = usageFields{
		required: []string{"input_tokens", "output_tokens"},
		known: []string{
			"total_tokens",
			"input_tokens_details", "input_tokens_details.cached_tokens",
			"input_tokens_details.cache_write_tokens",
			"output_tokens_details", "output_tokens_details.reasoning_tokens",
		},
	}
)

// usageSeen is what usage records showed of their shape: every field they
// carried and the total they stated. A stream may send its record in parts.
type usageSeen struct {
	fields []string
	total  int
	// raw is the record as the provider sent it, for the log. It holds
	// counts and field names, nothing of the prompt or answer.
	raw string
}

// seenIn reads the fields of one usage record, and of the objects in it.
func seenIn(raw []byte) *usageSeen {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	s := &usageSeen{raw: string(raw)}
	for name, v := range top {
		s.fields = append(s.fields, name)
		var inner map[string]json.RawMessage
		if json.Unmarshal(v, &inner) == nil {
			for sub := range inner {
				s.fields = append(s.fields, name+"."+sub)
			}
		}
	}
	if v, ok := top["total_tokens"]; ok {
		_ = json.Unmarshal(v, &s.total)
	}
	return s
}

// merge adds what another part of the same record showed.
func (s *usageSeen) merge(o *usageSeen) *usageSeen {
	switch {
	case s == nil:
		return o
	case o == nil:
		return s
	}
	return &usageSeen{
		fields: append(slices.Clone(s.fields), o.fields...), total: max(s.total, o.total),
		raw: s.raw + " " + o.raw,
	}
}

// against says which required fields the record lacked and which fields it
// had that f does not know.
func (s *usageSeen) against(f usageFields) (missing, unknown []string) {
	for _, name := range f.required {
		if !slices.Contains(s.fields, name) {
			missing = append(missing, name)
		}
	}
	for _, name := range s.fields {
		if !slices.Contains(f.required, name) && !slices.Contains(f.known, name) &&
			!slices.Contains(unknown, name) {
			unknown = append(unknown, name)
		}
	}
	slices.Sort(unknown)
	return missing, unknown
}

// UnmarshalJSON notes the record's fields as it decodes it.
func (u *tokenUsage) UnmarshalJSON(raw []byte) error {
	type plain tokenUsage
	if err := json.Unmarshal(raw, (*plain)(u)); err != nil {
		return err
	}
	u.seen = seenIn(raw)
	return nil
}

func (u *anthropicUsage) UnmarshalJSON(raw []byte) error {
	type plain anthropicUsage
	if err := json.Unmarshal(raw, (*plain)(u)); err != nil {
		return err
	}
	u.seen = seenIn(raw)
	return nil
}

func (u *responsesUsage) UnmarshalJSON(raw []byte) error {
	type plain responsesUsage
	if err := json.Unmarshal(raw, (*plain)(u)); err != nil {
		return err
	}
	u.seen = seenIn(raw)
	return nil
}

// usageFieldsOf is the shape of the usage record c's answer carries, or false
// for an answer whose record is not checked.
func (c *call) usageFieldsOf(m policy.Model) (usageFields, bool) {
	if c.sendsNative(m) {
		switch c.surf.dialect.(type) {
		case anthropicDialect:
			return anthropicUsageFields, true
		case responsesDialect:
			return responsesUsageFields, true
		}
		return usageFields{}, false
	}
	switch c.surf.kind {
	case policy.KindChat, policy.KindCompletion:
		return chatUsageFields, true
	case policy.KindEmbedding:
		return embeddingUsageFields, true
	}
	return usageFields{}, false
}

// Checks of a usage record, the label they are counted under.
const (
	checkMissing   = "missing_field"
	checkOutput    = "no_output"
	checkInput     = "no_input"
	checkCache     = "cache_above_input"
	checkUncounted = "total_above_parts"
)

// usageCheckMinBody and usageCheckBytesPerToken set when an input count is
// far below its request: a body of at least 16 KiB with no media, reported
// at under one token per 64 bytes. Text runs at about 4 bytes a token.
const (
	usageCheckMinBody       = 16 << 10
	usageCheckBytesPerToken = 64
)

// checkUsage checks the usage record of a call on the deployment's key, and
// counts and logs what fails. It leaves the bill as the record says.
func (s *Server) checkUsage(c *call, b *body) {
	if !c.model.PlatformKey || c.usage == nil {
		return
	}
	provider := billedProvider(c.model)
	fail := func(check, why string) {
		s.failedCheck(provider, c.alias, check, why, c.usage, httpx.LogIDs(c.r.Context()))
	}
	if c.usage.seen != nil {
		if f, ok := c.usageFieldsOf(c.model); ok {
			missing, unknown := c.usage.seen.against(f)
			s.noteUnknown(provider, c.alias, unknown)
			if len(missing) > 0 {
				fail(checkMissing, "it lacks "+strings.Join(missing, ", "))
			}
		}
		// The total may count what the parts do not, such as reasoning.
		if t := c.usage.seen.total; t > c.ev.InputTokens+c.ev.OutputTokens &&
			c.surf.kind != policy.KindEmbedding {
			fail(checkUncounted, "it states a larger total than its parts")
		}
	}
	ev := &c.ev
	switch c.surf.kind {
	case policy.KindChat, policy.KindCompletion, policy.KindEmbedding:
	default:
		// A transcription may report only seconds, a rerank only input.
		return
	}
	switch {
	case ev.InputTokens == 0:
		fail(checkInput, "it reports no input")
	case c.received >= usageCheckMinBody && ev.InputTokens*usageCheckBytesPerToken < c.received &&
		mediaIn(c.sent(b)) == (media{}):
		fail(checkInput, "it reports far less input than was sent")
	case ev.OutputTokens == 0 && c.wrote:
		fail(checkOutput, "it reports no output, but the model wrote some")
	case ev.CachedInputTokens+ev.CacheWriteTokens > ev.InputTokens:
		fail(checkCache, "its cached tokens are more than its input")
	}
}

// guardUsageCheck checks the fields of the usage record of a filter's or
// route step's question on the deployment's key, as checkUsage does a
// request's.
func (s *Server) guardUsageCheck(ctx context.Context, m policy.Model, u *tokenUsage) {
	if !m.PlatformKey || u == nil || u.seen == nil || m.Kind == policy.KindDecision {
		// A decision's record is the gateway's own translation.
		return
	}
	provider := billedProvider(m)
	missing, unknown := u.seen.against(chatUsageFields)
	s.noteUnknown(provider, m.Alias, unknown)
	if len(missing) > 0 {
		s.failedCheck(provider, m.Alias, checkMissing, "it lacks "+strings.Join(missing, ", "), u,
			httpx.LogIDs(ctx))
	}
}

// failedCheck counts a failed check and logs it with the raw record, which is
// what a correction of the usage row starts from.
func (s *Server) failedCheck(provider, alias, check, why string, u *tokenUsage, attrs ...any) {
	s.metrics.UsageCheck(provider, check)
	raw := ""
	if u.seen != nil {
		raw = u.seen.raw
	}
	attrs = append([]any{"provider", provider, "model", alias, "check", check, "usage", raw}, attrs...)
	s.log.Warn("a usage record on the deployment's key looks wrong, so the call may be billed "+
		"too little: "+why, attrs...)
}

// firstTime reports whether this process meets what for the first time at
// provider, so a field every record carries is logged once, not per call.
func (s *Server) firstTime(provider, what string) bool {
	_, seen := s.loggedOnce.LoadOrStore(provider+"\x00"+what, struct{}{})
	return !seen
}

// noteUnknown counts the fields a record had that the gateway does not know,
// and logs each the first time this process sees it.
func (s *Server) noteUnknown(provider, alias string, unknown []string) {
	for _, field := range unknown {
		s.metrics.UsageUnknownField(provider, field)
		if s.firstTime(provider, "field "+field) {
			s.log.Warn("a usage record has a field the gateway does not know; check whether it "+
				"is billed", "provider", provider, "model", alias, "field", field)
		}
	}
}
