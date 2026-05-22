// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// Package corpus reads newline-delimited hostname corpora (plain text or gzip) and extracts
// the hostname from the common dataset line formats: plain FQDN, Rapid7 FDNS JSON, Tranco
// CSV, SecLists count-label, and zone-file records. It is shared by the training tools so the
// input handling stays consistent across them.
package corpus

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// scanBufferSize is the maximum line length tolerated by the scanner. FDNS datasets contain
// very long lines, so the default bufio limit (64 KB) is insufficient.
const scanBufferSize = 4 * 1024 * 1024

// Stream reads path (plain or gzip-compressed) and calls fn with the hostname extracted from
// each non-empty, non-comment line. Lines that yield no hostname are skipped. Files with
// hundreds of millions of lines are handled via streaming (O(1) memory per line).
func Stream(path string, fn func(hostname string)) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer f.Close() //nolint:errcheck

	// Detect gzip by sniffing the first 512 bytes, then rewind.
	head := make([]byte, 512)
	n, _ := f.Read(head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}

	var reader io.Reader = f
	if mt := http.DetectContentType(head[:n]); mt == "application/gzip" || mt == "application/x-gzip" {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("gzip: %w", err)
		}
		defer gz.Close() //nolint:errcheck
		reader = gz
	}

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, scanBufferSize), scanBufferSize)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if h := ExtractHostname(line); h != "" {
			fn(h)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan: %w", err)
	}
	return nil
}

// ExtractHostname attempts to parse a hostname from various line formats:
//   - Plain FQDN: "api.example.com"
//   - FDNS JSON:  {"name":"api.example.com",...}
//   - Tranco CSV: "1,google.com"  (rank,fqdn — leading numeric field before comma)
//   - SecLists:   "5617 www"      (count label — leading numeric field before space)
//   - Zone file:  "api.example.com. 300 IN A 1.2.3.4"
//
// The returned hostname has any trailing dot stripped. It returns "" when no hostname can be
// recovered.
func ExtractHostname(line string) string {
	// JSON format (Rapid7 FDNS).
	if strings.HasPrefix(line, "{") {
		if idx := strings.Index(line, `"name":"`); idx >= 0 {
			rest := line[idx+8:]
			if end := strings.Index(rest, `"`); end >= 0 {
				return strings.TrimSuffix(rest[:end], ".")
			}
		}
		return ""
	}

	// Tranco CSV format: "RANK,fqdn" — first field is a decimal integer.
	if idx := strings.IndexByte(line, ','); idx > 0 && isAllDigits(line[:idx]) {
		return strings.TrimSuffix(line[idx+1:], ".")
	}

	// SecLists / zone-file format (whitespace-separated).
	if strings.ContainsAny(line, " \t") {
		fields := strings.Fields(line)
		// SecLists: "COUNT LABEL" — first field is a decimal integer.
		if len(fields) >= 2 && isAllDigits(fields[0]) {
			return strings.TrimSuffix(fields[1], ".")
		}
		// Zone file: "host.example.com. 300 IN A 1.2.3.4"
		if len(fields) > 0 {
			return strings.TrimSuffix(fields[0], ".")
		}
	}

	// Plain hostname.
	return strings.TrimSuffix(line, ".")
}

// isAllDigits reports whether s is a non-empty string of ASCII decimal digits.
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
