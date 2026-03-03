// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// mkdelta computes the marginal n-gram counts between two model versions.
//
// Usage:
//
//	go run ./cmd/mkdelta --prev prev_model.bin --new nlp_model.bin --output nlp_delta_20260301.bin
//
// The output is a valid NgramModel gob file containing only the counts added in
// the interval [prev, new].  Counts that decreased or stayed the same are clamped
// to zero and omitted.  The delta file uses the same format as a full model and
// can be merged via NgramModel.Merge.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/owasp-amass/amass-nlp/pkg/ngram"
)

func main() {
	prevPath := flag.String("prev", "", "Path to the previous model file (baseline)")
	newPath := flag.String("new", "", "Path to the new model file")
	outPath := flag.String("output", "", "Path to write the delta model")
	flag.Parse()

	if *prevPath == "" || *newPath == "" || *outPath == "" {
		fmt.Fprintln(os.Stderr, "usage: mkdelta --prev <prev.bin> --new <new.bin> --output <delta.bin>")
		os.Exit(1)
	}

	prev, err := ngram.LoadFile(*prevPath)
	if err != nil {
		log.Fatalf("mkdelta: load prev model %q: %v", *prevPath, err)
	}

	newModel, err := ngram.LoadFile(*newPath)
	if err != nil {
		log.Fatalf("mkdelta: load new model %q: %v", *newPath, err)
	}

	delta := computeDelta(prev, newModel)

	if err := delta.Save(*outPath); err != nil {
		log.Fatalf("mkdelta: save delta %q: %v", *outPath, err)
	}

	contexts := len(delta.Counts)
	var pairs int
	for _, m := range delta.Counts {
		pairs += len(m)
	}
	log.Printf("mkdelta: wrote %q — %d contexts, %d (ctx,char) pairs", *outPath, contexts, pairs)
}

// computeDelta returns a new NgramModel containing only the counts that
// increased between prev and newModel (i.e. max(0, new - prev)).
func computeDelta(prev, newModel *ngram.NgramModel) *ngram.NgramModel {
	delta := ngram.New(newModel.Order)

	for ctx, charMap := range newModel.Counts {
		for ch, newCnt := range charMap {
			var prevCnt uint32
			if prev.Counts[ctx] != nil {
				prevCnt = prev.Counts[ctx][ch]
			}
			if newCnt > prevCnt {
				if delta.Counts[ctx] == nil {
					delta.Counts[ctx] = make(map[byte]uint32)
				}
				inc := newCnt - prevCnt
				delta.Counts[ctx][ch] = inc
				delta.Total[ctx] += inc
			}
		}
	}

	return delta
}
