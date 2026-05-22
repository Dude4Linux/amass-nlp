// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// vocab builds the locale-conditioned subdomain vocabulary bundle consumed by the OWASP Amass
// NLP plugin. It reads one or more hostname corpora (ideally Certificate Transparency logs,
// which contain full FQDNs with real subdomains), classifies each host by public suffix into a
// locale group or the global baseline, and emits — per locale — the labels that are
// over-represented versus the baseline (differential frequency / log-odds).
//
// Usage:
//
//	go run ./cmd/vocab \
//	  --input ct_hostnames.txt \
//	  --min-count 25 \
//	  --top 1000 \
//	  --output nlp_vocab.bin \
//	  --per-country-dir ./out
//
// The bundle (nlp_vocab.bin) is gob-encoded and wire-compatible with the plugin's loader.
// With --per-country-dir, an additional nlp_vocab_<cc>.bin is written per country for the
// plugin's on-demand sync path.
package main

import (
	"flag"
	"log"
	"path/filepath"
	"sort"
	"strings"

	"github.com/owasp-amass/amass-nlp/pkg/corpus"
	"github.com/owasp-amass/amass-nlp/pkg/vocab"
)

func main() {
	var inputs multiFlag
	flag.Var(&inputs, "input", "Hostname corpus file (repeatable; plain text or gzip)")
	output := flag.String("output", "nlp_vocab.bin", "Output vocabulary bundle path")
	perCountryDir := flag.String("per-country-dir", "", "If set, also write nlp_vocab_<cc>.bin per country into this directory")
	minCount := flag.Int("min-count", 5, "Minimum in-group occurrences for a token")
	topN := flag.Int("top", 1000, "Maximum tokens per locale (0 = unlimited)")
	alpha := flag.Float64("alpha", 0.5, "Additive smoothing constant for the log-odds estimate")
	flag.Parse()

	if len(inputs) == 0 {
		log.Fatal("at least one --input file is required")
	}

	b := vocab.NewBuilder()
	for _, path := range inputs {
		var n int64
		if err := corpus.Stream(path, func(h string) {
			b.Add(h)
			n++
		}); err != nil {
			log.Fatalf("error reading %s: %v", path, err)
		}
		log.Printf("read %s: %d hostnames", path, n)
	}

	logStats(b.Stats())

	bundle := b.Build(vocab.BuildOptions{MinCount: *minCount, TopN: *topN, Alpha: *alpha})
	if len(bundle) == 0 {
		log.Fatal("no vocabulary produced — corpus has too few locale-specific subdomains; " +
			"supply larger ccTLD corpora (e.g. CT logs) or lower --min-count")
	}

	if err := vocab.SaveBundle(*output, bundle); err != nil {
		log.Fatalf("failed to save bundle: %v", err)
	}
	log.Printf("wrote bundle %s (%d country vocabularies)", *output, len(bundle))
	for _, cc := range sortedKeys(bundle) {
		log.Printf("  %s: %d tokens", cc, len(bundle[cc].Tokens))
	}

	if *perCountryDir != "" {
		for _, cc := range sortedKeys(bundle) {
			path := filepath.Join(*perCountryDir, "nlp_vocab_"+cc+".bin")
			if err := vocab.SaveLocale(path, bundle[cc]); err != nil {
				log.Fatalf("failed to write %s: %v", path, err)
			}
		}
		log.Printf("wrote %d per-country files to %s", len(bundle), *perCountryDir)
	}
}

// logStats prints corpus coverage per partition in a stable order.
func logStats(stats map[string]vocab.GroupStat) {
	names := make([]string, 0, len(stats))
	for name := range stats {
		names = append(names, name)
	}
	sort.Strings(names)
	log.Printf("corpus coverage:")
	for _, name := range names {
		st := stats[name]
		log.Printf("  %-8s distinct=%-7d total=%d", name, st.Distinct, st.Total)
	}
}

func sortedKeys(b vocab.Bundle) []string {
	keys := make([]string, 0, len(b))
	for k := range b {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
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
