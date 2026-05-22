// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

package corpus

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestExtractHostname(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{"plain", "api.example.com", "api.example.com"},
		{"plain trailing dot", "api.example.com.", "api.example.com"},
		{"fdns json", `{"name":"api.example.com","type":"A","value":"1.2.3.4"}`, "api.example.com"},
		{"fdns json trailing dot", `{"name":"api.example.com.","type":"A"}`, "api.example.com"},
		{"json no name", `{"type":"A","value":"1.2.3.4"}`, ""},
		{"tranco csv", "1,google.com", "google.com"},
		{"tranco csv high rank", "999999,sub.example.org", "sub.example.org"},
		{"seclists count label", "5617 www", "www"},
		{"zone file", "api.example.com. 300 IN A 1.2.3.4", "api.example.com"},
		{"comma but not numeric", "a,b.example.com", "a,b.example.com"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ExtractHostname(c.line); got != c.want {
				t.Fatalf("ExtractHostname(%q) = %q, want %q", c.line, got, c.want)
			}
		})
	}
}

func TestIsAllDigits(t *testing.T) {
	for _, c := range []struct {
		s    string
		want bool
	}{
		{"123", true}, {"0", true}, {"", false}, {"12a", false}, {"-1", false}, {" 1", false},
	} {
		if got := isAllDigits(c.s); got != c.want {
			t.Fatalf("isAllDigits(%q) = %v, want %v", c.s, got, c.want)
		}
	}
}

func TestStreamPlain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hosts.txt")
	content := "api.example.com\n\n# comment\n1,google.com\n5617 www\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	var got []string
	if err := Stream(path, func(h string) { got = append(got, h) }); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	want := []string{"api.example.com", "google.com", "www"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Stream = %v, want %v", got, want)
	}
}

func TestStreamGzip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hosts.txt.gz")

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write([]byte("a.example.de\nb.example.jp\n")); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	var got []string
	if err := Stream(path, func(h string) { got = append(got, h) }); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	want := []string{"a.example.de", "b.example.jp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Stream(gzip) = %v, want %v", got, want)
	}
}

func TestStreamMissingFile(t *testing.T) {
	if err := Stream(filepath.Join(t.TempDir(), "nope.txt"), func(string) {}); err == nil {
		t.Fatal("expected error streaming missing file")
	}
}
