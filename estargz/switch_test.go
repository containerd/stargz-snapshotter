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

package estargz_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"

	"fmt"
	"testing"

	e "github.com/containerd/stargz-snapshotter/estargz"
	"github.com/containerd/stargz-snapshotter/estargz/externaltoc"
)

// Embedding only the required interface forces a factory call per member.
type freshCompressor struct{ e.Compressor }

func TestSwitchLevelBetweenAppends(t *testing.T) {
	for _, external := range []bool{false, true} {
		for _, min := range []int{0, 1, 64, 65536} {
			for _, swap := range []bool{false, true} {
				if !external && swap {
					continue
				}
				for _, change := range []bool{false, true} {
					t.Run(fmt.Sprintf("external=%t/min=%d/swap=%t/change=%t", external, min, swap, change), func(t *testing.T) {
						encode := func(forceFresh bool) []byte {
							inline := e.NewGzipCompressorWithLevel(gzip.BestCompression)
							ext := externaltoc.NewGzipCompressionWithLevel(nil, gzip.BestCompression).(*externaltoc.GzipCompression)
							var codec e.Compressor = inline
							if external {
								codec = ext
							}
							if forceFresh {
								codec = freshCompressor{codec}
							}
							var out bytes.Buffer
							w := e.NewWriterWithCompressor(&out, codec)
							w.MinChunkSize = min
							for i := 0; i < 2; i++ {
								if change && i == 1 {
									*inline = *e.NewGzipCompressorWithLevel(gzip.NoCompression)
									if swap {
										ext.GzipCompressor = externaltoc.NewGzipCompressorWithLevel(gzip.NoCompression)
									} else {
										*ext.GzipCompressor = *externaltoc.NewGzipCompressorWithLevel(gzip.NoCompression)
									}
								}
								var src bytes.Buffer
								tw := tar.NewWriter(&src)
								data := bytes.Repeat([]byte("aaabbbccc"), 4096)
								if err := tw.WriteHeader(&tar.Header{Name: fmt.Sprint(i), Mode: 0644, Size: int64(len(data))}); err != nil {
									t.Fatal(err)
								}
								if _, err := tw.Write(data); err != nil {
									t.Fatal(err)
								}
								if err := tw.Close(); err != nil {
									t.Fatal(err)
								}
								if err := w.AppendTar(&src); err != nil {
									t.Fatal(err)
								}
							}
							if _, err := w.Close(); err != nil {
								t.Fatal(err)
							}
							if external {
								if _, err := ext.WriteTOCTo(&out); err != nil {
									t.Fatal(err)
								}
							}
							return out.Bytes()
						}
						want, got := encode(true), encode(false)
						if !bytes.Equal(want, got) {
							t.Error("output differs from fresh factory")
						}
					})
				}
			}
		}
	}
}
