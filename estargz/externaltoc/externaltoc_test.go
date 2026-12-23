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

package externaltoc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"sync/atomic"
	"testing"

	"github.com/containerd/stargz-snapshotter/estargz"
	"github.com/containerd/stargz-snapshotter/estargz/internal/gzipreuse"
)

// TestGzipEStargz tests gzip-based external TOC eStargz
func TestGzipEStargz(t *testing.T) {
	testRunner := &estargz.TestRunner{
		TestingT: t,
		Runner: func(testingT estargz.TestingT, name string, run func(t estargz.TestingT)) {
			tt, ok := testingT.(*testing.T)
			if !ok {
				testingT.Fatal("TestingT is not a *testing.T")
				return
			}

			tt.Run(name, func(t *testing.T) {
				run(t)
			})
		},
	}

	estargz.CompressionTestSuite(testRunner,
		gzipControllerWithLevel(gzip.NoCompression),
		gzipControllerWithLevel(gzip.BestSpeed),
		gzipControllerWithLevel(gzip.BestCompression),
		gzipControllerWithLevel(gzip.DefaultCompression),
		gzipControllerWithLevel(gzip.HuffmanOnly),
	)
}

func gzipControllerWithLevel(compressionLevel int) estargz.TestingControllerFactory {
	return func() estargz.TestingController {
		compressor := NewGzipCompressorWithLevel(compressionLevel)
		decompressor := NewGzipDecompressor(func() ([]byte, error) {
			buf := new(bytes.Buffer)
			if _, err := compressor.WriteTOCTo(buf); err != nil {
				return nil, err
			}
			return buf.Bytes(), nil
		})
		return &gzipController{compressor, decompressor}
	}
}

type gzipController struct {
	*GzipCompressor
	*GzipDecompressor
}

func (gc *gzipController) String() string {
	return fmt.Sprintf("externaltoc_gzip_compression_level=%v", gc.compressionLevel)
}

// TestStream tests the passed estargz blob contains the specified list of streams.
func (gc *gzipController) TestStreams(t estargz.TestingT, b []byte, streams []int64) {
	estargz.CheckGzipHasStreams(t, b, streams)
}

func (gc *gzipController) DiffIDOf(t estargz.TestingT, b []byte) string {
	return estargz.GzipDiffIDOf(t, b)
}

// Tests footer encoding, size, and parsing of gzip-based eStargz.
func TestGzipFooter(t *testing.T) {
	footer, err := gzipFooterBytes()
	if err != nil {
		t.Fatalf("failed gzipFooterBytes: %v", err)
	}
	if len(footer) != FooterSize {
		t.Fatalf("footer length was %d, not expected %d. got bytes: %q", len(footer), FooterSize, footer)
	}
	_, gotTOCOffset, _, err := (&GzipDecompressor{}).ParseFooter(footer)
	if err != nil {
		t.Fatalf("failed to parse footer, footer: %x: err: %v", footer, err)
	}
	if gotTOCOffset != -1 {
		t.Fatalf("ParseFooter(footerBytes) must return -1 for external toc but got %d", gotTOCOffset)
	}
}

// Embedding must not opt a custom Writer implementation into reuse.
type countingCompression struct {
	*GzipCompression
	calls atomic.Int64
}

func (c *countingCompression) Writer(w io.Writer) (estargz.WriteFlushCloser, error) {
	c.calls.Add(1)
	return c.GzipCompression.Writer(w)
}

func TestExternalGzipReuse(t *testing.T) {
	var src bytes.Buffer
	tw := tar.NewWriter(&src)
	for i := 0; i < 24; i++ {
		payload := bytes.Repeat([]byte{byte(i)}, 128+i*103)
		if err := tw.WriteHeader(&tar.Header{Name: fmt.Sprint(i), Mode: 0644, Size: int64(len(payload))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{gzip.NoCompression, gzip.BestSpeed, gzip.BestCompression, gzip.DefaultCompression, gzip.HuffmanOnly} {
		for _, minSize := range []int{0, 64} {
			t.Run(fmt.Sprintf("level=%d/min=%d", level, minSize), func(t *testing.T) {
				build := func(wrapped bool) [4]string {
					g := NewGzipCompressionWithLevel(nil, level).(*GzipCompression)
					c := &countingCompression{GzipCompression: g}
					var codec estargz.Compression = g
					if wrapped {
						codec = c
					}
					b, err := estargz.Build(io.NewSectionReader(bytes.NewReader(src.Bytes()), 0, int64(src.Len())), estargz.WithCompression(codec), estargz.WithChunkSize(1024), estargz.WithMinChunkSize(minSize), estargz.WithParallelism(4))
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(b)
					if closeErr := b.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
					if err != nil {
						t.Fatal(err)
					}
					if wrapped && minSize == 0 && c.calls.Load() < 24 {
						t.Fatalf("custom Writer bypassed, got %d calls", c.calls.Load())
					}
					var toc bytes.Buffer
					if _, err := g.WriteTOCTo(&toc); err != nil {
						t.Fatal(err)
					}
					return [4]string{string(data), toc.String(), b.DiffID().String(), b.TOCDigest().String()}
				}
				if build(true) != build(false) {
					t.Error("reuse changed layer, sidecar or digests")
				}
			})
		}
	}
}

// The byte comparisons also pass if the optimization is disabled. Exercise
// both external factories with a closed member, then switch its level.
func TestExternalGzipMemberReuse(t *testing.T) {
	for _, combined := range []bool{false, true} {
		codec := NewGzipCompressionWithLevel(nil, gzip.BestCompression).(*GzipCompression)
		var c estargz.Compressor = codec.GzipCompressor
		if combined {
			c = codec
		}
		var cache gzipreuse.Cache
		var previous estargz.WriteFlushCloser
		for i := 0; i < 3; i++ {
			if i == 2 {
				*codec.GzipCompressor = *NewGzipCompressorWithLevel(gzip.BestSpeed)
			}
			sink := cache.Destination(io.Discard, c)
			gz, err := c.Writer(sink)
			if err != nil {
				t.Fatal(err)
			}
			if (i == 1 && gz != previous) || (i == 2 && gz == previous) {
				t.Fatalf("combined=%v member %d: wrong reuse", combined, i)
			}
			if _, err := gz.Write([]byte("data")); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			previous = gz
		}
	}
}
