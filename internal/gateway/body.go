package gateway

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// body is a shallow view of a JSON request body. Only the top level is split,
// into spans of the original bytes, since messages can be hundreds of kilobytes.
type body struct {
	fields map[string]json.RawMessage
	// order keeps the client's field order for the forwarded request.
	order []string
}

var (
	errNotObject = errors.New("request body must be a JSON object")
	// errMalformed should be unreachable after json.Valid. It turns a bug in
	// the walk into a refusal, not a panic.
	errMalformed = errors.New("request body is malformed")
)

func parseBody(raw []byte) (*body, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("request body is empty")
	}
	fields, order, err := splitValid(raw)
	if err != nil {
		return nil, err
	}
	if err := checkKeys(fields); err != nil {
		return nil, err
	}
	return &body{fields: fields, order: order}, nil
}

// bodyDecoders are reused: a decoder's state is worth keeping at thousands of
// requests a second.
var bodyDecoders = sync.Pool{New: func() any { return jsontext.NewDecoder(new(bytes.Buffer)) }}

// splitValid validates raw and splits its top level in one pass, since bodies
// can be hundreds of kilobytes. It accepts what json.Valid accepts: a repeated
// key, and invalid UTF-8.
func splitValid(raw []byte) (map[string]json.RawMessage, []string, error) {
	dec := bodyDecoders.Get().(*jsontext.Decoder)
	// Reset parses straight from a bytes.Buffer, without copying it.
	dec.Reset(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	defer func() {
		// An empty buffer, so the pool does not keep raw alive.
		dec.Reset(new(bytes.Buffer))
		bodyDecoders.Put(dec)
	}()

	if dec.PeekKind() != '{' {
		if !json.Valid(raw) {
			return nil, nil, syntaxError(raw)
		}
		return nil, nil, errNotObject
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, nil, syntaxError(raw)
	}
	const typicalFields = 16
	fields := make(map[string]json.RawMessage, typicalFields)
	order := make([]string, 0, typicalFields)
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return nil, nil, syntaxError(raw)
		}
		// Read now: a token is only valid until the next read.
		key := name.String()
		val, err := dec.ReadValue()
		if err != nil {
			return nil, nil, syntaxError(raw)
		}
		// The span is cut from raw by offset, so it outlives the decoder.
		end := int(dec.InputOffset())
		// A repeated key keeps its last value, like decoding into a map.
		if _, seen := fields[key]; !seen {
			order = append(order, key)
		}
		fields[key] = raw[end-len(val) : end]
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, nil, syntaxError(raw)
	}
	// Anything but space after the object makes it invalid, as for json.Valid.
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, nil, syntaxError(raw)
	}
	return fields, order, nil
}

// readNames are the keys the gateway reads anywhere in a request.
var readNames = foldedNames(
	"_meta", "action", "arguments", "call_id", "content", "data", "definition", "description", "documents",
	"disable_parallel_tool_use", "file_data", "filename", "format", "id", "image_url", "input", "input_schema",
	"instructions", "max_completion_tokens", "max_output_tokens", "max_tokens",
	"media_type", "messages", "model", "name", "namespace", "output", "parallel_tool_calls",
	"parameters", "prompt", "query", "refusal", "role", "schema", "source", "stop_sequences",
	"stream", "stream_options", "strict", "syntax", "system", "temperature", "text", "title",
	"tool_choice", "tool_use_id", "tools", "top_k", "top_p", "type", "url", "variables",
)

func foldedNames(names ...string) map[string]string {
	out := make(map[string]string, len(names))
	for _, n := range names {
		out[foldKey(n)] = n
	}
	return out
}

// foldKey folds case like encoding/json does when matching keys, so "CONTENT"
// and "ſystem" fold like "content" and "system".
func foldKey(k string) string {
	return strings.Map(func(r rune) rune { return unicode.ToUpper(unicode.ToLower(r)) }, k)
}

// checkKeys refuses a key the gateway reads when spelled with other case.
// Filters match keys exactly, but encoding/json and maybe the inference server
// do not, so a model could read text under "Content" that no filter saw.
func checkKeys[V any](obj map[string]V) error {
	for k := range obj {
		if n, ok := readNames[foldKey(k)]; ok && n != k {
			return fmt.Errorf("the key '%s' must be spelled '%s'", k, n)
		}
	}
	return nil
}

// syntaxError re-reads an invalid body to borrow encoding/json's message,
// which names the offset of the error.
func syntaxError(raw []byte) error {
	var probe json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return err
	}
	return errors.New("request body is not valid JSON")
}

// splitObject returns each top-level value as a sub-slice of raw. raw must
// have passed json.Valid, since this only counts brackets and skips strings.
func splitObject(raw []byte) (map[string]json.RawMessage, []string, error) {
	const typicalFields = 16
	fields := make(map[string]json.RawMessage, typicalFields)
	order := make([]string, 0, typicalFields)
	err := walkObject(raw, func(quoted, val []byte) error {
		var key string
		if err := json.Unmarshal(quoted, &key); err != nil {
			return err
		}
		// A repeated key keeps its last value, like decoding into a map.
		if _, seen := fields[key]; !seen {
			order = append(order, key)
		}
		fields[key] = val
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return fields, order, nil
}

// topLevel returns the value of key at the top level of raw, the last one if
// it repeats, without splitting the rest. Like splitObject, it trusts raw.
func topLevel(raw []byte, key string) (json.RawMessage, bool) {
	var found json.RawMessage
	err := walkObject(raw, func(quoted, val []byte) error {
		name := quoted[1 : len(quoted)-1]
		if bytes.IndexByte(name, '\\') >= 0 {
			// An escaped key, such as "usage", is decoded to compare.
			var k string
			if json.Unmarshal(quoted, &k) != nil || k != key {
				return nil
			}
		} else if string(name) != key {
			return nil
		}
		found = val
		return nil
	})
	return found, err == nil && found != nil
}

// walkObject calls fn with each top-level key, quotes included, and its value.
func walkObject(raw []byte, fn func(quoted, val []byte) error) error {
	i := skipSpace(raw, 0)
	if i == len(raw) || raw[i] != '{' {
		return errNotObject
	}
	i++
	for {
		i = skipSpace(raw, i)
		if i == len(raw) {
			return errMalformed
		}
		switch raw[i] {
		case '}':
			return nil
		case ',':
			i++
			continue
		case '"':
		default:
			return errMalformed
		}

		keyStart, keyEnd := i, endOfString(raw, i)
		if keyEnd-keyStart < 2 {
			return errMalformed
		}
		i = skipSpace(raw, keyEnd)
		if i == len(raw) || raw[i] != ':' {
			return errMalformed
		}

		i = skipSpace(raw, i+1)
		valEnd := endOfValue(raw, i)
		if err := fn(raw[keyStart:keyEnd], raw[i:valEnd]); err != nil {
			return err
		}
		i = valEnd
	}
}

func skipSpace(raw []byte, i int) int {
	for i < len(raw) {
		switch raw[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// endOfString returns the index just past the string opening at i. It jumps
// from quote to quote, since prompts are mostly string bytes.
func endOfString(raw []byte, i int) int {
	start := i + 1
	for i = start; i < len(raw); i++ {
		q := bytes.IndexByte(raw[i:], '"')
		if q < 0 {
			return len(raw)
		}
		i += q
		slashes := 0
		for j := i - 1; j >= start && raw[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			return i + 1
		}
	}
	return len(raw)
}

func endOfValue(raw []byte, i int) int {
	switch {
	case i == len(raw):
		return i
	case raw[i] == '"':
		return endOfString(raw, i)
	case raw[i] == '{', raw[i] == '[':
		depth := 0
		for i < len(raw) {
			switch raw[i] {
			case '"':
				i = endOfString(raw, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return i
	default:
		for ; i < len(raw); i++ {
			switch raw[i] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return i
			}
		}
		return i
	}
}

// nullLiteral is treated as absent, since decoding null leaves a zero value
// that would read as "the client sent 0".
var nullLiteral = []byte("null")

func (b *body) value(key string) (json.RawMessage, bool) {
	raw, ok := b.fields[key]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), nullLiteral) {
		return nil, false
	}
	return raw, true
}

func (b *body) str(key string) (string, bool) {
	raw, ok := b.value(key)
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func (b *body) boolean(key string) (bool, bool) {
	raw, ok := b.value(key)
	if !ok {
		return false, false
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return false, false
	}
	return v, true
}

// ceiling reads an output-token ceiling however it is spelled: 4096, 4096.0,
// 4e3 or "4096". It is a float64 so all of these decode, and so a value too
// large for an int still compares against the limit.
func (b *body) ceiling(key string) (float64, bool) {
	raw, ok := b.value(key)
	if !ok {
		return 0, false
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, false
		}
		var err error
		if f, err = strconv.ParseFloat(strings.TrimSpace(s), 64); err != nil {
			return 0, false
		}
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// clone copies the body's top level, so a change to one copy leaves the other
// alone. A field's bytes are shared: they are replaced, never written into.
// A nil body clones to nil.
func (b *body) clone() *body {
	if b == nil {
		return nil
	}
	return &body{fields: maps.Clone(b.fields), order: slices.Clone(b.order)}
}

func (b *body) set(key string, raw json.RawMessage) {
	if _, exists := b.fields[key]; !exists {
		b.order = append(b.order, key)
	}
	b.fields[key] = raw
}

// remove drops the keys and reports whether any was there.
func (b *body) remove(keys ...string) bool {
	removed := false
	for _, key := range keys {
		if _, exists := b.fields[key]; !exists {
			continue
		}
		delete(b.fields, key)
		b.order = slices.DeleteFunc(b.order, func(k string) bool { return k == key })
		removed = true
	}
	return removed
}

func (b *body) setString(key, val string) {
	raw, _ := json.Marshal(val)
	b.set(key, raw)
}

// prependSystem puts a system message first in the messages array, splicing
// bytes so the messages are never decoded. It reports false if there is no
// array.
func (b *body) prependSystem(content string) bool {
	raw, ok := b.value("messages")
	if !ok {
		return false
	}
	arr := bytes.TrimSpace(raw)
	if len(arr) < 2 || arr[0] != '[' || arr[len(arr)-1] != ']' {
		return false
	}
	msg, err := json.Marshal(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{"system", content})
	if err != nil {
		return false
	}
	rest := bytes.TrimSpace(arr[1 : len(arr)-1])
	out := make([]byte, 0, len(msg)+len(rest)+3)
	out = append(out, '[')
	out = append(out, msg...)
	if len(rest) > 0 {
		out = append(out, ',')
		out = append(out, rest...)
	}
	out = append(out, ']')
	b.set("messages", out)
	return true
}

// firstUserMessage returns the raw content of the first user message. The
// opening prompt is the same on every call of a task, so it identifies the
// task. Malformed elements are skipped, since this only labels a usage row.
func (b *body) firstUserMessage() (json.RawMessage, bool) {
	raw, ok := b.value("messages")
	if !ok {
		return nil, false
	}
	var opening json.RawMessage
	eachElement(raw, func(elem []byte) bool {
		fields, _, err := splitObject(elem)
		if err != nil {
			return true
		}
		var role string
		if json.Unmarshal(fields["role"], &role) != nil || role != "user" {
			return true
		}
		// Without content, the whole element still hashes the same each time.
		opening = elem
		if content, ok := fields["content"]; ok {
			opening = content
		}
		return false
	})
	return opening, opening != nil
}

// eachElement calls fn with each value of a JSON array until fn returns false.
// Values are not decoded.
func eachElement(raw json.RawMessage, fn func(elem []byte) bool) {
	arr := bytes.TrimSpace(raw)
	if len(arr) < 2 || arr[0] != '[' {
		return
	}
	for i := 1; ; {
		i = skipSpace(arr, i)
		if i >= len(arr) || arr[i] == ']' {
			return
		}
		if arr[i] == ',' {
			i++
			continue
		}
		end := endOfValue(arr, i)
		if end <= i {
			return
		}
		if !fn(arr[i:end]) {
			return
		}
		i = end
	}
}

// ensureUsageInStream asks the upstream for token counts on a stream, which
// vLLM and OpenAI only send when asked. It reports whether the gateway added
// the flag; if so, the usage-only chunk is removed on the way back, since a
// client may not cope with a chunk without choices.
func (b *body) ensureUsageInStream() (injected bool) {
	var opts map[string]json.RawMessage
	if raw, ok := b.value("stream_options"); !ok || json.Unmarshal(raw, &opts) != nil || opts == nil {
		opts = map[string]json.RawMessage{}
	}
	if inc, ok := opts["include_usage"]; ok {
		var v bool
		if json.Unmarshal(inc, &v) == nil && v {
			return false // the client asked; the chunk is theirs to receive
		}
	}
	opts["include_usage"] = json.RawMessage("true")
	raw, err := json.Marshal(opts)
	if err != nil {
		return false
	}
	b.set("stream_options", raw)
	return true
}

func (b *body) encode() []byte {
	var buf bytes.Buffer
	buf.Grow(b.size() + 2)
	buf.WriteByte('{')
	for i, k := range b.order {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, _ := json.Marshal(k)
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(b.fields[k])
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func (b *body) size() int {
	n := 0
	for k, v := range b.fields {
		n += len(k) + len(v) + 4
	}
	return n
}
