package gateway

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// extractText is the text of one request body that filters and routers read:
// the strings a filter may rewrite, and how to put them back. Only prose
// counts. Tool-call arguments and audio are left out, since rewriting them
// could produce a request the plane rejects. That is a real limit of this
// guardrail.
func extractText(b *body, kind policy.Kind) (*treeDoc, error) {
	switch kind {
	case policy.KindChat:
		return extractChat(b)
	case policy.KindCompletion:
		return extractScalar(b, "prompt"), nil
	case policy.KindRerank:
		return extractRerank(b)
	case policy.KindDecision:
		return extractDecisions(b)
	case policy.KindTranscription:
		// The audio is not text, as in a chat. The prompt and Mistral's
		// context_bias are the words a model is steered with.
		return extractScalar(b, "prompt", "context_bias"), nil
	default:
		return extractScalar(b, "input"), nil
	}
}

// extractChat is the text inside a messages array: string contents, and the
// text parts of multimodal ones. A part it cannot read is refused rather than
// skipped, as a model may read text no filter saw.
func extractChat(b *body) (*treeDoc, error) {
	if _, ok := b.value("messages"); !ok {
		return nil, errors.New("the 'messages' field is required")
	}
	d := newTreeDoc()
	msgs, err := d.root(b, "messages")
	if err != nil {
		return nil, err
	}
	arr, isArray := msgs.([]any)
	objs := d.objects(msgs)
	if msgs != nil && (!isArray || len(objs) != len(arr)) {
		return nil, errors.New("the 'messages' field must be an array of objects")
	}
	for _, msg := range objs {
		if err := addChatContent(d, msg); err != nil {
			return nil, err
		}
		// Chat templates such as Qwen's show earlier reasoning to the model.
		if err := addText(d, msg, "reasoning_content"); err != nil {
			return nil, err
		}
		if err := addText(d, msg, "reasoning"); err != nil {
			return nil, err
		}
	}
	if err := d.readable(); err != nil {
		return nil, err
	}
	return d, nil
}

// addChatContent collects a message's content: a string, or an array of
// parts, where vLLM also reads a plain string as a text part.
func addChatContent(d *treeDoc, msg map[string]any) error {
	switch content := msg["content"].(type) {
	case nil:
	case string:
		d.addField(msg, "content")
	case []any:
		for i, e := range content {
			switch part := e.(type) {
			case string:
				d.add(part, func(r string) { content[i] = r })
			case map[string]any:
				if err := checkKeys(part); err != nil {
					return err
				}
				if err := addChatPart(d, part); err != nil {
					return err
				}
			default:
				return errors.New("each part of a message's 'content' must be a string or an object")
			}
		}
	default:
		return errors.New("a message's 'content' must be a string or an array")
	}
	return nil
}

// chatMediaParts carry no text a filter could read: audio, video, files and
// image embeddings pass through unchanged. Images are read apart.
var chatMediaParts = map[string]bool{
	"image_embeds": true, "input_audio": true, "audio_url": true, "video_url": true,
	"file": true,
}

// addChatPart collects the text of one content part. OpenAI and vLLM read
// refusals and the Responses API's text parts in a chat too.
func addChatPart(d *treeDoc, part map[string]any) error {
	t, _ := part["type"].(string)
	switch {
	case t == "text" || t == "input_text" || t == "output_text" ||
		t == "" && part["text"] != nil:
		return addText(d, part, "text")
	case t == "refusal":
		return addText(d, part, "refusal")
	case t == "thinking":
		return addText(d, part, "thinking")
	case t == "search_result" || t == "document":
		addTextBlock(d, part)
		return nil
	case t == "image_url" || t == "input_image":
		d.addImage(part["image_url"])
		return nil
	case chatMediaParts[t]:
		return nil
	case t == "":
		return errors.New("a content part has no 'type'")
	default:
		return errors.New("a content part of type '" + t + "' cannot be read")
	}
}

// addText collects obj[key] when it is a string, and refuses any other value,
// which an upstream might still read as text.
func addText(d *treeDoc, obj map[string]any, key string) error {
	switch obj[key].(type) {
	case nil:
		return nil
	case string:
		d.addField(obj, key)
		return nil
	default:
		return errors.New("the '" + key + "' field must be a string")
	}
}

// extractRerank is the query and each document: a string, or the text of an
// object, as some rerank APIs take.
func extractRerank(b *body) (*treeDoc, error) {
	d := newTreeDoc()
	query, err := d.root(b, "query")
	if err != nil {
		return nil, err
	}
	switch query.(type) {
	case nil:
	case string:
		d.addField(d.roots, "query")
	default:
		return nil, errors.New("the 'query' field must be a string")
	}
	// llama.cpp also reads the documents from "texts", as Hugging Face's
	// text embeddings inference names them.
	for _, field := range []string{"documents", "texts"} {
		docs, err := d.root(b, field)
		if err != nil {
			return nil, err
		}
		if err := addDocuments(d, field, docs); err != nil {
			return nil, err
		}
	}
	if d.err != nil {
		return nil, d.err
	}
	return d, nil
}

// addDocuments collects the documents to rank: each a string, or an object
// with its text.
func addDocuments(d *treeDoc, field string, docs any) error {
	if docs == nil {
		return nil
	}
	arr, ok := docs.([]any)
	if !ok {
		return errors.New("the '" + field + "' field must be an array")
	}
	for i, e := range arr {
		switch doc := e.(type) {
		case string:
			d.add(doc, func(r string) { arr[i] = r })
		case map[string]any:
			if err := checkKeys(doc); err != nil {
				return err
			}
			if _, ok := doc["text"].(string); !ok {
				return errors.New("each object in '" + field + "' must have a string 'text'")
			}
			// Some rerank APIs rank other fields too, so text there would
			// reach the model unfiltered. An id as a number is fine.
			for k, v := range doc {
				if k != "text" && holdsText(v) {
					return errors.New("a document in '" + field + "' may hold text only in 'text', not in '" + k + "'")
				}
			}
			d.addField(doc, "text")
		case json.Number:
			// A number has no text to read.
		default:
			return errors.New("each entry in '" + field + "' must be a string or an object")
		}
	}
	return nil
}

// holdsText reports whether v is or contains a string.
func holdsText(v any) bool {
	switch v := v.(type) {
	case string:
		return true
	case []any:
		return slices.ContainsFunc(v, holdsText)
	case map[string]any:
		for _, e := range v {
			if holdsText(e) {
				return true
			}
		}
	}
	return false
}

// extractScalar is the text of fields that are each one string or an array,
// such as a completion's prompt. An array of token ids has no text.
func extractScalar(b *body, fields ...string) *treeDoc {
	d := newTreeDoc()
	for _, field := range fields {
		v, _ := d.root(b, field)
		d.addField(d.roots, field)
		arr, _ := v.([]any)
		for i, e := range arr {
			if s, ok := e.(string); ok {
				d.add(s, func(r string) { arr[i] = r })
			}
		}
	}
	return d
}

// addStrings collects every string in a decoded value. Keys are sorted, so a
// filter sees the same order each time.
//
// A built-in tool's result comes in many shapes, all read by the model, so
// with result set it reads every string but the opaque ones. A document in it
// is read as one in a message is, and an image or inline file is no text.
func addStrings(d *treeDoc, v any, result bool) {
	switch v := v.(type) {
	case map[string]any:
		if result {
			switch v["type"] {
			case "document":
				addTextBlock(d, v)
				return
			case "image", "base64":
				return
			}
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if result && opaqueKeys[k] {
				continue
			}
			e := v[k]
			if s, ok := e.(string); ok {
				d.add(s, func(n string) { v[k] = n })
				continue
			}
			addStrings(d, e, result)
		}
	case []any:
		for i, e := range v {
			if s, ok := e.(string); ok {
				d.add(s, func(n string) { v[i] = n })
				continue
			}
			addStrings(d, e, result)
		}
	}
}

// opaqueKeys hold what no model reads as text in a built-in tool's result:
// encrypted content, names a rewrite would break, and fixed values.
var opaqueKeys = map[string]bool{
	"type": true, "encrypted_content": true, "encrypted_index": true,
	"file_id": true, "tool_use_id": true, "call_id": true, "id": true,
	"media_type": true, "error_code": true, "retrieved_at": true, "page_age": true,
}
