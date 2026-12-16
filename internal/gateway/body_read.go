package gateway

import (
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// bodyReadTimeout limits how long a client may take to send its body, so a
// slow upload cannot hold memory forever.
const bodyReadTimeout = 2 * time.Minute

// readBody reads a body of at most limit bytes, compressed or not. A body
// too large, in an unknown encoding, or that will not decompress is answered
// by refuse, in the caller's shape. Any other error means the client left
// mid-upload and needs no answer.
func readBody(w http.ResponseWriter, r *http.Request, limit int64,
	refuse func(status int, code, msg string),
) ([]byte, bool) {
	// The deadline is lifted after: the connection is still read while the
	// answer streams, to notice a hang-up. Not every writer supports one.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout))
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	var src io.Reader = http.MaxBytesReader(w, r.Body, limit)
	enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	compressed := enc != "" && enc != "identity"
	size := 0
	if !compressed {
		// Content-Length is only a claim, so a client cannot make the gateway
		// reserve more than maxPresize before it sends anything.
		size = int(min(r.ContentLength, limit, maxPresize))
	}
	switch enc {
	case "", "identity":
	case "gzip", "x-gzip", "deflate":
		var (
			zr  io.ReadCloser
			err error
		)
		if enc == "deflate" {
			zr, err = zlib.NewReader(src)
		} else {
			zr, err = gzip.NewReader(src)
		}
		if err != nil {
			refuse(http.StatusBadRequest, "invalid_body", "the request body is not valid "+enc)
			return nil, false
		}
		defer func() { _ = zr.Close() }()
		// The limit also applies after unpacking, so a small upload cannot
		// fill memory.
		src = io.LimitReader(zr, limit+1)
	default:
		refuse(http.StatusUnsupportedMediaType, "unsupported_encoding",
			"the gateway reads a request body plain, gzip or deflate, not "+enc)
		return nil, false
	}
	raw, err := readAll(src, size)
	if err == nil && int64(len(raw)) > limit {
		err = &http.MaxBytesError{Limit: limit}
	}
	if err == nil {
		return raw, true
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		refuse(http.StatusRequestEntityTooLarge, "request_too_large",
			"the request body exceeds the gateway's limit")
	} else if compressed {
		// A client that went away mid-upload is sent this too, and never
		// reads it.
		refuse(http.StatusBadRequest, "invalid_body", "the request body could not be decompressed: "+err.Error())
	}
	return nil, false
}

// maxPresize is the most readBody sets aside up front. A coding agent's
// request is rarely larger; a larger one grows from there.
const maxPresize = 2 << 20

// readAll is io.ReadAll starting from room for size bytes. io.ReadAll reads
// into growing chunks and copies them into one slice at the end, so a large
// body is held twice for a moment and leaves its chunks behind as garbage.
func readAll(src io.Reader, size int) ([]byte, error) {
	// One byte more, so the read that finds the end needs no new room.
	b := make([]byte, 0, max(size, 511)+1)
	for {
		n, err := src.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return b, err
		}
		if len(b) == cap(b) {
			b = append(b, 0)[:len(b)]
		}
	}
}

// readCapped reads r to the end, and fails when it holds more than limit
// bytes rather than returning the first limit of them.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	// One byte past the limit tells a long answer from one that fits exactly.
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(raw)) > limit {
		err = fmt.Errorf("it is larger than the limit of %d bytes", limit)
	}
	return raw, err
}
