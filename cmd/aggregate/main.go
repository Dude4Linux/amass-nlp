// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// aggregate merges N operator contribution delta files into a single aggregated delta.
// Each contributor's counts are scaled by --scale before merging, preventing any single
// operator from dominating the community model.
//
// Usage:
//
//	go run ./cmd/aggregate \
//	  --input contrib1.bin \
//	  --input contrib2.bin \
//	  --scale 0.1 \
//	  --output aggregated_contribs.bin
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/owasp-amass/amass-nlp/pkg/ngram"
)

func main() {
	var inputs multiFlag
	flag.Var(&inputs, "input", "Contribution delta file to merge (repeatable)")
	scale := flag.Float64("scale", 0.1, "Scale factor applied to each contributor's counts")
	output := flag.String("output", "aggregated_contribs.bin", "Output aggregated delta file path")
	flag.Parse()

	if len(inputs) == 0 {
		fmt.Fprintln(os.Stderr, "usage: aggregate --input contrib1.bin [--input contrib2.bin ...] [--scale 0.1] --output aggregated.bin")
		os.Exit(1)
	}

	if *scale <= 0 || *scale > 1 {
		fmt.Fprintf(os.Stderr, "aggregate: --scale must be in (0, 1], got %g\n", *scale)
		os.Exit(1)
	}

	agg := ngram.New(ngram.DefaultOrder)

	for _, path := range inputs {
		contrib, err := ngram.LoadFile(path)
		if err != nil {
			log.Fatalf("aggregate: load %q: %v", path, err)
		}
		agg.Merge(contrib, *scale)
		log.Printf("aggregate: merged %q (order=%d, contexts=%d)", path, contrib.Order, len(contrib.Counts))
	}

	if err := agg.Save(*output); err != nil {
		log.Fatalf("aggregate: save %q: %v", *output, err)
	}
	log.Printf("aggregate: wrote %q — %d contexts from %d contributor(s) at scale %.3f",
		*output, len(agg.Counts), len(inputs), *scale)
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
