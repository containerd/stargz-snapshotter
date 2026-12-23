/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

package estargz

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"runtime"
	"testing"
	"weak"

	"github.com/containerd/stargz-snapshotter/estargz/internal/gzipreuse"
)

type stamps struct {
	*GzipCompressor
	count int
}

func (s *stamps) Writer(dst io.Writer) (WriteFlushCloser, error) {
	s.count++
	w := gzip.NewWriter(dst)
	w.Name = "custom"
	return w, nil
}

func TestGzipCloseErrorAndCustomWriter(t *testing.T) {
	for _, pending := range []bool{false, true} {
		w := NewWriter(io.Discard)
		if err := w.condOpenGz(); err != nil {
			t.Fatal(err)
		}
		if _, err := w.gz.Write([]byte("stream")); err != nil {
			t.Fatal(err)
		}
		if pending {
			w.MinChunkSize = 1
			if err := w.cutGz(); err != nil {
				t.Fatal(err)
			}
			if w.pending == nil || *w.gzipCache != (gzipreuse.Cache{}) {
				t.Fatal("pending writer available for reuse")
			}
			w.pending.sink.w = badSink{}
		} else {
			w.cur.sink.w = badSink{}
		}
		if err := w.closeGz(); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
		if *w.gzipCache != (gzipreuse.Cache{}) {
			t.Fatal("retained after failure")
		}
	}
	c := &stamps{GzipCompressor: NewGzipCompressor()}
	w := NewWriterWithCompressor(io.Discard, c)
	data, _ := sampleTar(t, 16, 200, compressibleContent)
	if err := w.AppendTar(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if c.count < 16 {
		t.Fatal("custom compressor bypassed", c.count)
	}
}

type badSink struct{}

func (badSink) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestGzipEncoderReuse(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		w := NewWriter(io.Discard)
		if grouped {
			w.MinChunkSize = 1
		}
		var prev io.WriteCloser
		var older io.WriteCloser
		for i := 0; i < 9; i++ {
			if err := w.condOpenGz(); err != nil {
				t.Fatal(err)
			}
			current := w.cur.gz
			if *w.gzipCache != (gzipreuse.Cache{}) {
				t.Fatal("spare aliases a live writer")
			}
			if grouped {
				if current == prev || (i >= 2 && current != older) {
					t.Fatalf("bad pending reuse at stream %d", i)
				}
			} else if i > 0 && current != prev {
				t.Fatal("closed writer was not reset")
			}
			if _, err := w.gz.Write([]byte("hello")); err != nil {
				t.Fatal(err)
			}
			if err := w.cutGz(); err != nil {
				t.Fatal(err)
			}
			if grouped && (w.pending == nil || w.pending.gz != current) {
				t.Fatal("bad spare ownership")
			}
			older, prev = prev, current
		}
		if err := w.closeGz(); err != nil {
			t.Fatal(err)
		}
		if *w.gzipCache != (gzipreuse.Cache{}) || w.pending != nil || w.cur != nil || w.uncompressedCounter.WriteCloser != nil {
			t.Fatal("writer retained at shutdown")
		}
	}
}

type retainingCompressor struct {
	*GzipCompressor
	dst io.Writer
}

func (c *retainingCompressor) Writer(dst io.Writer) (WriteFlushCloser, error) {
	c.dst = dst // A pooled encoder can retain its last output until Reset.
	return c.GzipCompressor.Writer(dst)
}

func TestRetainedDestinationReleasesWriter(t *testing.T) {
	c := &retainingCompressor{GzipCompressor: NewGzipCompressor()}
	ref := func() weak.Pointer[Writer] {
		w := NewWriterWithCompressor(io.Discard, c)
		if err := w.condOpenGz(); err != nil {
			t.Fatal(err)
		}
		if _, ok := w.cur.gz.(*gzip.Writer); !ok {
			t.Fatalf("embedded compressor got %T", w.cur.gz)
		}
		if _, err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return weak.Make(w)
	}()
	for range 3 {
		runtime.GC()
		if ref.Value() == nil {
			break
		}
	}
	if ref.Value() != nil {
		t.Fatal("retained output keeps layer writer alive")
	}
	runtime.KeepAlive(c)
}

func TestGzipInvalidLevelAfterReuse(t *testing.T) {
	c := NewGzipCompressor()
	w := NewWriterWithCompressor(io.Discard, c)
	if err := w.condOpenGz(); err != nil {
		t.Fatal(err)
	}
	if err := w.cutGz(); err != nil {
		t.Fatal(err)
	}
	*c = *NewGzipCompressorWithLevel(10)
	if err := w.condOpenGz(); err == nil {
		t.Fatal("idle encoder hid an invalid new compression level")
	}
}

func TestGzipLosslessReuse(t *testing.T) {
	data, _ := sampleTar(t, 12, 8192, compressibleContent)
	encode := func(c Compressor) []byte {
		var buf bytes.Buffer
		w := NewWriterWithCompressor(&buf, c)
		w.ChunkSize = 1024
		w.MinChunkSize = 64
		if err := w.AppendTarLossLess(bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	if !bytes.Equal(encode(NewGzipCompressor()), encode(struct{ Compressor }{NewGzipCompressor()})) {
		t.Fatal("lossless gzip output changed")
	}
}
