package gateway

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
)

var (
	dataPrefix = []byte("data:")
	doneMarker = []byte("[DONE]")
	usageKey   = []byte(`"usage"`)
	deltaKey   = []byte(`"delta"`)
	finishKey  = []byte(`"finish_reason"`)
	errorKey   = []byte(`"error"`)
)

// maxEventBytes is how much of one event is held before it is forwarded
// without its blank line. Anything this large is not the usage-only chunk.
const maxEventBytes = 1 << 20

// tokenUsage is the usage record of streamed and buffered responses. The tags
// are the OpenAI field names; everywhere else Keera says input and output.
type tokenUsage struct {
	InputTokens  int `json:"prompt_tokens"`
	OutputTokens int `json:"completion_tokens"`
	// InputDetails is how much of the prompt the provider read from its cache
	// and wrote to it; see policy.Model.Cost. Both are part of InputTokens. A
	// self-hosted plane sends none, meaning no cache.
	InputDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
		// CacheWriteHourTokens is the part of CacheWriteTokens kept for an
		// hour, which costs more. Only Anthropic's own API reports it.
		CacheWriteHourTokens int `json:"-"`
	} `json:"prompt_tokens_details"`
	// AudioMillis is how much audio a transcription heard. See
	// transcriptionUsage.
	AudioMillis int64 `json:"-"`
	// seen is the record's shape, for checkUsage.
	seen *usageSeen
}

// cached is how much of the prompt the provider did not have to read again.
func (u *tokenUsage) cached() int {
	if u == nil {
		return 0
	}
	return u.InputDetails.CachedTokens
}

// tokens is the record in the terms prices are given in.
func (u *tokenUsage) tokens() policy.Tokens {
	if u == nil {
		return policy.Tokens{}
	}
	return policy.Tokens{
		Input:          u.InputTokens,
		CachedInput:    u.InputDetails.CachedTokens,
		CacheWrite:     u.InputDetails.CacheWriteTokens,
		CacheWriteHour: u.InputDetails.CacheWriteHourTokens,
		Output:         u.OutputTokens,
	}
}

// streamStats is what a piped stream tells the gateway about what it carried.
type streamStats struct {
	// usage is the upstream's record, or nil if the stream ended first, as
	// when the client disconnects.
	usage *tokenUsage
	// deltas counts chunks with generated content. vLLM sends one per token,
	// so this estimates the output when no usage record came.
	deltas int
	// firstAt is when the first token (text, reasoning or a tool call) reached
	// the client. Events like the role do not count.
	firstAt time.Time
	// partial says usage was pieced together from a stream that ended early.
	partial bool
	// cut is why a stream read to its end is still not a whole answer: an
	// upstream error, or no finish reason. It is only recorded.
	cut error
}

// sseLines reads a server-sent event stream one line at a time. It uses
// ReadSlice, since ReadBytes would allocate for every token. A line longer
// than the buffer is held until its newline, so it is never read as two.
type sseLines struct {
	rd   *bufio.Reader
	part []byte
	// limit caps part, so an upstream that never sends a newline cannot fill
	// memory.
	limit int64
}

func newSSELines(src io.Reader, limit int64) *sseLines {
	return &sseLines{rd: bufio.NewReaderSize(src, readBuffer), limit: limit}
}

// readBuffer is what one read holds. Any smaller event, such as a token, is
// read without copying.
const readBuffer = 32 << 10

// next returns the next line, terminator included, and the error that ended
// the read. The slice is valid only until the next call, as with ReadSlice.
func (l *sseLines) next() ([]byte, error) {
	for {
		frag, err := l.rd.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if int64(len(l.part)+len(frag)) > l.limit {
				l.part = l.part[:0]
				return nil, errEventTooLarge
			}
			l.part = append(l.part, frag...)
			continue
		}
		if len(l.part) == 0 {
			return frag, err
		}
		l.part = append(l.part, frag...)
		line := l.part
		l.part = l.part[:0]
		return line, err
	}
}

// eachLine calls line for every line of a stream, and end once it stops, so
// a last event without its blank line still counts. EOF is not an error; a
// failed read is returned after end.
func eachLine(src io.Reader, limit int64, line func([]byte) error, end func() error) error {
	lines := newSSELines(src, limit)
	for {
		l, readErr := lines.next()
		if len(l) > 0 {
			if err := line(l); err != nil {
				return err
			}
		}
		if readErr != nil {
			if err := end(); err != nil {
				return err
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// pipeSSE forwards a server-sent event stream, flushing every event, while
// watching for the usage record. dropUsageEvent removes the usage-only chunk
// the gateway asked for itself. alias, when set, becomes every chunk's model
// name. limit caps one line.
func pipeSSE(dst io.Writer, flush func(), src io.Reader, alias string,
	dropUsageEvent bool, limit int64,
) (streamStats, error) {
	p := &ssePipe{dst: dst, flush: flush, dropUsage: dropUsageEvent}
	if alias != "" {
		p.name, _ = json.Marshal(alias)
	}
	// The last event waits for end, which knows whether the stream broke off.
	err := eachLine(src, limit, p.add, func() error { return nil })
	p.stats.cut = p.failure()
	if endErr := p.end(err); err == nil {
		err = endErr
	}
	return p.stats, err
}

// end forwards the last event, or ends a stream that broke off with an error
// event. The OpenAI SDKs stop quietly when a stream closes, [DONE] or not, so
// without it a cut answer reads as a whole one. They raise the error event.
func (p *ssePipe) end(readErr error) error {
	if p.done || p.finished || p.upstreamErr != "" {
		return p.emit()
	}
	// The event under way has no blank line, so no client would read it, and
	// the error written after it would join it.
	p.event = p.event[:0]
	msg := cutMessage(cmp.Or(readErr, p.stats.cut))
	if errors.Is(readErr, errEventTooLarge) {
		msg = readErr.Error()
	}
	event := append([]byte("data: "), httpx.ErrorBody("server_error", "upstream_error", msg)...)
	_, err := p.dst.Write(append(event, '\n', '\n'))
	p.flush()
	return err
}

// failure is why a stream read to its end is still not a whole answer, or
// nil, as chatChunks.failure decides for a translated one.
func (p *ssePipe) failure() error { return endedFailure(p.upstreamErr, p.finished) }

// ssePipe is the state of one piped stream.
type ssePipe struct {
	dst   io.Writer
	flush func()
	// name is the alias, JSON-encoded once.
	name      []byte
	dropUsage bool
	// renamed is a reused buffer for the chunk with the alias in it.
	renamed []byte

	stats     streamStats
	event     []byte
	usageOnly bool
	// generated says this event or an earlier one carries a token. Once set,
	// no chunk is decoded for it again.
	generated bool
	// finished says a chunk gave a finish reason, which every backend sends
	// at the end of a whole answer. upstreamErr is an error sent in place of
	// a chunk.
	finished    bool
	upstreamErr string
	// done says [DONE] came, after which a client reads nothing more.
	done bool
}

// add adds one line to the current event, and forwards the event once it is
// complete or too large to hold.
func (p *ssePipe) add(line []byte) error {
	p.event = append(p.event, line...)
	trimmed := bytes.TrimRight(line, "\r\n")
	switch {
	case len(trimmed) == 0:
		// A blank line: the event is complete.
		return p.emit()
	case bytes.HasPrefix(trimmed, dataPrefix):
		payload := bytes.TrimSpace(trimmed[len(dataPrefix):])
		if bytes.Equal(payload, doneMarker) {
			p.done = true
		} else {
			inspect(payload, &p.stats, &p.usageOnly)
			p.generated = p.generated || generated(payload)
			p.finished = p.finished || hasValue(payload, finishKey)
			if hasValue(payload, errorKey) {
				p.upstreamErr = upstreamText(payload)
			}
		}
	}
	if len(p.event) > maxEventBytes {
		return p.emit()
	}
	return nil
}

// emit forwards the gathered event, unless it is the usage-only chunk the
// gateway asked for itself.
func (p *ssePipe) emit() error {
	if len(p.event) == 0 {
		return nil
	}
	if !p.usageOnly || !p.dropUsage {
		if p.generated && p.stats.firstAt.IsZero() {
			p.stats.firstAt = time.Now()
		}
		out := p.event
		if p.name != nil {
			if start, end, ok := modelValue(out); ok {
				p.renamed = appendRenamed(p.renamed[:0], out, p.name, start, end)
				out = p.renamed
			}
		}
		if _, err := p.dst.Write(out); err != nil {
			return err
		}
		p.flush()
	}
	p.event = p.event[:0]
	p.usageOnly = false
	return nil
}

// inspect pulls what the gateway needs out of one chunk. A cheap byte search
// comes first, so content chunks never reach the JSON decoder.
func inspect(payload []byte, stats *streamStats, usageOnly *bool) {
	if bytes.Contains(payload, deltaKey) {
		stats.deltas++
	}
	if !hasUsage(payload) {
		return
	}
	var chunk struct {
		Usage   *tokenUsage       `json:"usage"`
		Choices []json.RawMessage `json:"choices"`
	}
	if err := json.Unmarshal(payload, &chunk); err != nil || chunk.Usage == nil {
		return
	}
	stats.usage = chunk.Usage
	*usageOnly = len(chunk.Choices) == 0
}

// generated reports whether a chat or text completion chunk carries a token
// the model wrote. Reasoning counts, since the model has started. vLLM and
// llama.cpp call it reasoning_content, others reasoning.
func generated(payload []byte) bool {
	var chunk struct {
		Choices []struct {
			Text  string `json:"text"`
			Delta struct {
				Content          string            `json:"content"`
				ReasoningContent string            `json:"reasoning_content"`
				Reasoning        string            `json:"reasoning"`
				ToolCalls        []json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	// A field of an unexpected type fails the decode but the rest is still
	// read, so the error is ignored.
	_ = json.Unmarshal(payload, &chunk)
	for _, c := range chunk.Choices {
		d := c.Delta
		if c.Text != "" || d.Content != "" || d.ReasoningContent != "" || d.Reasoning != "" ||
			len(d.ToolCalls) > 0 {
			return true
		}
	}
	return false
}

// hasUsage reports whether payload has a non-null usage. With include_usage,
// OpenAI sends "usage":null in every chunk; only the last needs decoding.
func hasUsage(payload []byte) bool { return hasValue(payload, usageKey) }

// hasValue reports whether payload has key with a non-null value, without
// decoding it. Quotes in a string are escaped, so the quoted key followed by
// a colon is always a key.
func hasValue(payload, key []byte) bool {
	_, after, ok := bytes.Cut(payload, key)
	if !ok {
		return false
	}
	rest := bytes.TrimLeft(after, " \t\r\n")
	if !bytes.HasPrefix(rest, []byte(":")) {
		return false
	}
	rest = bytes.TrimLeft(rest[1:], " \t\r\n")
	return !bytes.HasPrefix(rest, []byte("null"))
}

// flushBeforeRead holds back a stream's flushes until the gateway reads from
// the upstream again. A flush is a system call, and one per token was most of
// a stream's CPU. The pipes read through a bufio.Reader, so the events of one
// read go out in one write, and a busy gateway flushes less.
//
// A timer writes pings while the read waits, so writes and flushes share one
// lock, and a flush asked for during the wait happens at once.
type flushBeforeRead struct {
	src     io.Reader
	dst     io.Writer
	flusher *http.ResponseController

	mu      sync.Mutex
	pending bool
	waiting bool
}

func (f *flushBeforeRead) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dst.Write(p)
}

func (f *flushBeforeRead) Read(p []byte) (int, error) {
	f.mu.Lock()
	f.flush()
	f.waiting = true
	f.mu.Unlock()
	n, err := f.src.Read(p)
	f.mu.Lock()
	f.waiting = false
	f.mu.Unlock()
	return n, err
}

// later is the flush the pipes call after each event.
func (f *flushBeforeRead) later() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = true
	if f.waiting {
		f.flush()
	}
}

func (f *flushBeforeRead) now() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flush()
}

func (f *flushBeforeRead) flush() {
	if f.pending {
		_ = f.flusher.Flush()
		f.pending = false
	}
}

// usageFromResponse pulls the usage record out of a complete, non-streamed
// response body. Only the top level is split, since the answer can be long and
// usage is all that is read.
func usageFromResponse(raw []byte) *tokenUsage {
	if !bytes.Contains(raw, usageKey) {
		return nil
	}
	val, ok := topLevel(raw, "usage")
	if !ok {
		return nil
	}
	var usage *tokenUsage
	if json.Unmarshal(val, &usage) != nil {
		return nil
	}
	return usage
}

// rerankUsage reads a rerank's usage record. vLLM and Infomaniak send only
// total_tokens, which is all input, since a rerank writes nothing.
func rerankUsage(raw []byte) *tokenUsage {
	var envelope struct {
		Usage *struct {
			Prompt int `json:"prompt_tokens"`
			Total  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Usage == nil {
		return nil
	}
	in := envelope.Usage.Prompt
	if in == 0 {
		in = envelope.Usage.Total
	}
	return &tokenUsage{InputTokens: in}
}

// scanSSE walks the data payloads of a server-sent event stream, joining an
// event's data lines and skipping the terminator. limit caps one payload.
func scanSSE(src io.Reader, limit int64, fn func(payload []byte) error) error {
	// data is reused for every event, to avoid an allocation per token. fn
	// must not keep what it is given.
	var data []byte

	complete := func() error {
		if len(data) == 0 {
			return nil
		}
		payload := data
		data = data[:0]
		if bytes.Equal(bytes.TrimSpace(payload), doneMarker) {
			return nil
		}
		return fn(payload)
	}

	return eachLine(src, limit, func(line []byte) error {
		trimmed := bytes.TrimRight(line, "\r\n")
		switch {
		case len(trimmed) == 0:
			return complete()
		case bytes.HasPrefix(trimmed, dataPrefix):
			chunk := bytes.TrimSpace(trimmed[len(dataPrefix):])
			if int64(len(data)+len(chunk)) > limit {
				return errEventTooLarge
			}
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, chunk...)
		}
		return nil
	}, complete)
}

// oaiStreamChunk is what fold reads of one chunk of a chat completion stream:
// the first choice, the usage record and the error.
type oaiStreamChunk struct {
	content      string
	reasoning    bool
	toolCalls    []oaiToolCallDelta
	finishReason string
	hasChoice    bool
	usage        *tokenUsage
	// failed is set when vLLM sends an error in place of a chunk.
	failed bool
}

// chunkReaders are reused, since one reads every token of a translated stream.
var chunkReaders = sync.Pool{New: func() any { return new(chunkReader) }}

type chunkReader struct {
	buf bytes.Buffer
	dec jsontext.Decoder
}

// readStreamChunk reads a chunk in one pass with a reused decoder, which
// costs a fraction of decoding it into a struct. Only the usage record and
// tool calls, which few chunks carry, are decoded.
func readStreamChunk(payload []byte) (chunk oaiStreamChunk, ok bool) {
	r := chunkReaders.Get().(*chunkReader)
	// The decoder parses straight from a bytes.Buffer, without copying it.
	r.buf = *bytes.NewBuffer(payload)
	r.dec.Reset(&r.buf, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	defer func() {
		// An empty buffer, so the pool does not keep payload alive.
		r.buf = bytes.Buffer{}
		r.dec.Reset(&r.buf)
		chunkReaders.Put(r)
	}()

	dec := &r.dec
	err := eachField(dec, func(name []byte) error {
		switch string(name) {
		case "usage":
			v, err := dec.ReadValue()
			if err != nil || bytes.Equal(v, nullLiteral) {
				return err
			}
			// Decoded into its own variable, so that only this chunk
			// allocates for it.
			var usage *tokenUsage
			err = json.Unmarshal(v, &usage)
			chunk.usage = usage
			return err
		case "error":
			v, err := dec.ReadValue()
			chunk.failed = !bytes.Equal(v, nullLiteral)
			return err
		case "choices":
			return readChoices(dec, &chunk)
		}
		return dec.SkipValue()
	})
	if err != nil {
		return chunk, false
	}
	_, err = dec.ReadToken()
	return chunk, err == io.EOF
}

// readChoices reads the first choice of a chunk and skips the others.
func readChoices(dec *jsontext.Decoder, chunk *oaiStreamChunk) error {
	return eachElem(dec, func(i int) error {
		if i > 0 {
			return dec.SkipValue()
		}
		chunk.hasChoice = true
		return eachField(dec, func(name []byte) error {
			switch string(name) {
			case "delta":
				return eachField(dec, func(name []byte) error { return readDelta(dec, name, chunk) })
			case "finish_reason":
				v, err := dec.ReadValue()
				chunk.finishReason = stringValue(v)
				return err
			}
			return dec.SkipValue()
		})
	})
}

func readDelta(dec *jsontext.Decoder, name []byte, chunk *oaiStreamChunk) error {
	switch string(name) {
	case "content":
		v, err := dec.ReadValue()
		chunk.content = stringValue(v)
		return err
	case "reasoning_content", "reasoning":
		v, err := dec.ReadValue()
		chunk.reasoning = chunk.reasoning || len(v) > 2 && v[0] == '"'
		return err
	case "tool_calls":
		v, err := dec.ReadValue()
		if err != nil {
			return err
		}
		var calls []oaiToolCallDelta
		err = json.Unmarshal(v, &calls)
		chunk.toolCalls = calls
		return err
	}
	return dec.SkipValue()
}

// eachField reads an object, or null, calling fn at each name, unquoted. fn
// must read the value.
func eachField(dec *jsontext.Decoder, fn func(name []byte) error) error {
	if done, err := openValue(dec, '{'); done || err != nil {
		return err
	}
	for dec.PeekKind() != '}' {
		quoted, err := dec.ReadValue()
		if err != nil {
			return err
		}
		name := quoted[1 : len(quoted)-1]
		if bytes.IndexByte(name, '\\') >= 0 {
			// An escaped name, such as "\u0075sage", is decoded to compare.
			if name, err = jsontext.AppendUnquote(nil, quoted); err != nil {
				return err
			}
		}
		if err := fn(name); err != nil {
			return err
		}
	}
	_, err := dec.ReadToken()
	return err
}

// eachElem reads an array, or null, calling fn at each element. fn must read
// the element.
func eachElem(dec *jsontext.Decoder, fn func(i int) error) error {
	if done, err := openValue(dec, '['); done || err != nil {
		return err
	}
	for i := 0; dec.PeekKind() != ']'; i++ {
		if err := fn(i); err != nil {
			return err
		}
	}
	_, err := dec.ReadToken()
	return err
}

// openValue reads the start of an object or array. A null is read whole, and
// done.
func openValue(dec *jsontext.Decoder, kind jsontext.Kind) (done bool, err error) {
	tok, err := dec.ReadToken()
	switch {
	case err != nil:
		return true, err
	case tok.Kind() == 'n':
		return true, nil
	case tok.Kind() != kind:
		return true, errMalformed
	}
	return false, nil
}

// stringValue decodes a JSON string, or returns "" for anything else.
func stringValue(v []byte) string {
	if len(v) < 2 || v[0] != '"' {
		return ""
	}
	if inner := v[1 : len(v)-1]; bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return string(inner)
	}
	var s string
	_ = json.Unmarshal(v, &s)
	return s
}

// oaiToolCallDelta is one fragment of a streamed tool call.
type oaiToolCallDelta struct {
	// Index is which of several parallel tool calls this fragment belongs to.
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// chatChunks is what a translated stream learns from a chat completion stream
// besides its content. The Messages and Responses streams embed it.
type chatChunks struct {
	finishReason string
	usage        *tokenUsage
	// deltas counts chunks the model wrote into, reasoning included. A
	// client that hangs up is charged on it.
	deltas int
	// firstAt is when the first token arrived. A translation drops reasoning,
	// so this can be before the client's first event.
	firstAt time.Time
	// upstreamErr is an error message the upstream sent mid-stream.
	upstreamErr string
}

// fold reads one chunk: it keeps the usage record and the finish reason, and
// hands the text and each tool-call fragment on, in that order.
func (c *chatChunks) fold(payload []byte, text func(string) error,
	tool func(index int, tc oaiToolCallDelta) error,
) error {
	chunk, ok := readStreamChunk(payload)
	if !ok {
		// An unreadable chunk is skipped; the rest is still worth delivering.
		return nil
	}
	if chunk.usage != nil {
		c.usage = chunk.usage
	}
	if chunk.failed {
		c.upstreamErr = upstreamText(payload)
		return nil
	}
	if !chunk.hasChoice {
		// The usage-only chunk. Its numbers go into the closing event.
		return nil
	}
	if chunk.content != "" || chunk.reasoning || len(chunk.toolCalls) > 0 {
		if c.firstAt.IsZero() {
			c.firstAt = time.Now()
		}
		c.deltas++
	}
	if chunk.finishReason != "" {
		c.finishReason = chunk.finishReason
	}
	if chunk.content != "" {
		if err := text(chunk.content); err != nil {
			return err
		}
	}
	for _, tc := range chunk.toolCalls {
		index := 0
		if tc.Index != nil {
			index = *tc.Index
		}
		if err := tool(index, tc); err != nil {
			return err
		}
	}
	return nil
}
