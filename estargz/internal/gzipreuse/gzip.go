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

// Package gzipreuse shares closed encoders between streams of a single
// eStargz writer. It is internal to the built-in gzip implementations.
package gzipreuse

import (
	"compress/gzip"
	"io"
	"reflect"
)

// Cache holds at most one idle encoder. Its zero value is ready for use.
// A worker can have two live streams while deciding whether to fold a tail.
type Cache struct {
	idle *Encoder
}

// Destination identifies the outer compressor so an embedded gzip factory
// cannot accidentally opt a custom Writer into reuse.
type Destination struct {
	io.Writer
	compressor reflect.Type
	cache      *Cache
}

func (c *Cache) Destination(w io.Writer, compressor any) *Destination {
	return &Destination{Writer: w, compressor: reflect.TypeOf(compressor), cache: c}
}

// For admits only the exact built-in compressor and its combined codec.
// Store just the type so pooled destinations do not retain the compressor.
func For[C, D any](w io.Writer) (*Destination, bool) {
	d, ok := w.(*Destination)
	return d, ok && (d.compressor == reflect.TypeFor[C]() || d.compressor == reflect.TypeFor[D]())
}

// Encoder belongs to the current stream until Close. Do not use it after
// Close, which returns it to the worker cache on success.
type Encoder struct {
	*gzip.Writer
	level int
	cache *Cache
}

// Open checks the current level on every stream. Reset retains the level
// used at construction, even if the caller has since replaced the codec.
func (d *Destination) Open(level int) (*Encoder, error) {
	e := d.cache.idle
	d.cache.idle = nil
	if e != nil && e.level == level {
		e.Reset(d.Writer)
	} else {
		gz, err := gzip.NewWriterLevel(d.Writer, level)
		if err != nil {
			return nil, err
		}
		e = &Encoder{Writer: gz, level: level}
	}
	e.cache = d.cache
	return e, nil
}

func (e *Encoder) Close() error {
	err := e.Writer.Close()
	if err == nil && e.cache != nil {
		e.cache.idle = e
	}
	e.cache = nil
	return err
}
