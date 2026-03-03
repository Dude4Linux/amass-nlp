// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// train builds an NgramModel from one or more newline-delimited hostname files and writes the
// resulting model to an output file in gob format.
//
// Usage:
//
//	go run ./cmd/train \
//	  --input rapid7_fdns.txt \
//	  --input ct_logs.txt \
//	  --order 4 \
//	  --output nlp_model.bin
//
// Input files may be plain text or gzip-compressed. Each line is expected to contain a single
// hostname (FQDN). The trainer extracts every label from every hostname and trains the model.
// Files with hundreds of millions of lines are handled via streaming (O(1) memory per line).
package main

import (
	"bufio"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/owasp-amass/amass-nlp/pkg/ngram"
)

func main() {
	var inputs multiFlag
	flag.Var(&inputs, "input", "Hostname file to train on (repeatable; plain text or gzip)")
	order := flag.Int("order", ngram.DefaultOrder, "N-gram order (context window = order-1)")
	output := flag.String("output", "nlp_model.bin", "Output model file path")
	flag.Parse()

	if len(inputs) == 0 {
		log.Fatal("at least one --input file is required")
	}

	model := ngram.New(*order)
	var totalLabels int64

	for _, path := range inputs {
		n, err := trainFile(model, path)
		if err != nil {
			log.Fatalf("error training on %s: %v", path, err)
		}
		totalLabels += n
		log.Printf("trained on %s: %d labels", path, n)
	}

	log.Printf("total labels seen: %d", totalLabels)
	log.Printf("unique contexts: %d", len(model.Counts))

	if err := model.Save(*output); err != nil {
		log.Fatalf("failed to save model: %v", err)
	}
	log.Printf("model saved to %s", *output)
}

// trainFile reads hostnames from path (plain or gzip) and trains model.
// Returns the number of labels ingested.
func trainFile(model *ngram.NgramModel, path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open: %w", err)
	}
	defer f.Close() //nolint:errcheck

	// Detect gzip by reading the first 512 bytes
	head := make([]byte, 512)
	n, _ := f.Read(head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, fmt.Errorf("seek: %w", err)
	}

	var reader io.Reader = f
	if mt := http.DetectContentType(head[:n]); mt == "application/gzip" || mt == "application/x-gzip" {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return 0, fmt.Errorf("gzip: %w", err)
		}
		defer gz.Close() //nolint:errcheck
		reader = gz
	}

	var count int64
	scanner := bufio.NewScanner(reader)
	// 4 MB line buffer — handles very long lines in FDNS datasets
	scanner.Buffer(make([]byte, 4*1024*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Support FDNS JSON format: {"name":"host.example.com","type":"A","value":"1.2.3.4"}
		// Extract just the hostname from common formats.
		hostname := extractHostname(line)
		if hostname == "" {
			continue
		}

		// Train on every label in the hostname.
		parts := strings.Split(hostname, ".")
		for _, label := range parts {
			label = strings.ToLower(strings.TrimSpace(label))
			if label != "" {
				model.Train(label)
				count++
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return count, fmt.Errorf("scan: %w", err)
	}
	return count, nil
}

// extractHostname attempts to parse a hostname from various line formats:
// - Plain FQDN:      "api.example.com"
// - FDNS JSON:       {"name":"api.example.com",...}
// - Tranco CSV:      "1,google.com"  (rank,fqdn — leading numeric field before comma)
// - SecLists:        "5617 www"      (count label — leading numeric field before space)
// - Zone file:       "api.example.com. 300 IN A 1.2.3.4"
func extractHostname(line string) string {
	// Try JSON format (Rapid7 FDNS)
	if strings.HasPrefix(line, "{") {
		if idx := strings.Index(line, `"name":"`); idx >= 0 {
			rest := line[idx+8:]
			if end := strings.Index(rest, `"`); end >= 0 {
				return strings.TrimSuffix(rest[:end], ".")
			}
		}
		return ""
	}

	// Try Tranco CSV format: "RANK,fqdn" — first field is a decimal integer.
	if idx := strings.IndexByte(line, ','); idx > 0 && isAllDigits(line[:idx]) {
		return strings.TrimSuffix(line[idx+1:], ".")
	}

	// Try SecLists / zone file format (whitespace-separated).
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

// multiFlag allows --input to be specified multiple times.
type multiFlag []string

func (f *multiFlag) String() string {
	return strings.Join(*f, ", ")
}

func (f *multiFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}
