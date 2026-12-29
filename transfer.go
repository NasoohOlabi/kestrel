package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Bound both the compressed upload and its expansion. Read to EOF so gzip
// verifies the checksum before we send anything upstream.
func readPayload(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, int) {
	return readEncoded(w, r, limit, nil)
}

func readEncoded(w http.ResponseWriter, r *http.Request, limit int64, dictionary []byte) ([]byte, int) {
	if r.ContentLength > limit {
		return nil, http.StatusRequestEntityTooLarge
	}
	var reader io.Reader = http.MaxBytesReader(w, r.Body, limit)
	var data bytes.Buffer
	switch strings.ToLower(strings.TrimSpace(strings.Join(r.Header.Values("Content-Encoding"), ","))) {
	case "", "identity":
		if r.ContentLength > 0 {
			// Leave space for ReadFrom's final EOF probe.
			data.Grow(int(r.ContentLength) + bytes.MinRead)
		}
	case "gzip":
		z, err := gzip.NewReader(reader)
		if err != nil {
			return nil, payloadError(err)
		}
		defer z.Close()
		reader = io.LimitReader(z, limit+1)
	case "deflate":
		if dictionary == nil {
			return nil, http.StatusUnsupportedMediaType
		}
		z, err := zlib.NewReaderDict(reader, dictionary)
		if err != nil {
			return nil, payloadError(err)
		}
		defer z.Close()
		reader = io.LimitReader(z, limit+1)
	default:
		return nil, http.StatusUnsupportedMediaType
	}
	n, err := data.ReadFrom(reader)
	if n > limit {
		return nil, http.StatusRequestEntityTooLarge
	}
	if err != nil {
		return nil, payloadError(err)
	}
	return data.Bytes(), http.StatusOK
}

func payloadError(err error) int {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func acceptsGzip(h http.Header) bool {
	gzipQ, wildcardQ, identityQ := -1.0, 0.0, 0.0
	for _, line := range h.Values("Accept-Encoding") {
		for part := range strings.SplitSeq(line, ",") {
			name, params, weighted := strings.Cut(part, ";")
			q := 1.0
			if weighted {
				key, value, _ := strings.Cut(params, "=")
				v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || !strings.EqualFold(strings.TrimSpace(key), "q") || !(v >= 0 && v <= 1) {
					v = 0
				}
				q = v
			}
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "gzip":
				gzipQ = q
			case "*":
				wildcardQ = q
			case "identity":
				identityQ = q
			}
		}
	}
	if gzipQ < 0 {
		gzipQ = wildcardQ
	}
	return gzipQ > 0 && gzipQ >= identityQ
}

var gzipWriters = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func writePayload(w http.ResponseWriter, r *http.Request, data []byte) {
	writeCompressed(w, r, data, 512, 0)
}

func writeCompressed(w http.ResponseWriter, r *http.Request, data []byte, threshold, overhead int) {
	h := w.Header()
	h.Add("Vary", "Accept-Encoding")
	if len(data) > threshold && acceptsGzip(r.Header) {
		var buf bytes.Buffer
		z := gzipWriters.Get().(*gzip.Writer)
		z.Reset(&buf)
		// bytes.Buffer writes cannot fail.
		_, _ = z.Write(data)
		_ = z.Close()
		z.Reset(io.Discard)
		gzipWriters.Put(z)
		if buf.Len()+overhead < len(data) {
			data = buf.Bytes()
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
