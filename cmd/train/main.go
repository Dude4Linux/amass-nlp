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
// Input files may be plain text or gzip-compressed; the supported line formats are documented
// in package corpus. The trainer extracts every label from every hostname and trains the
// model. Files with hundreds of millions of lines are handled via streaming.
package main

import (
	"flag"
	"log"
	"strings"

	"github.com/owasp-amass/amass-nlp/pkg/corpus"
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
		var n int64
		err := corpus.Stream(path, func(hostname string) {
			// Train on every label in the hostname.
			for _, label := range strings.Split(hostname, ".") {
				label = strings.ToLower(strings.TrimSpace(label))
				if label != "" {
					model.Train(label)
					n++
				}
			}
		})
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

// multiFlag allows --input to be specified multiple times.
type multiFlag []string

func (f *multiFlag) String() string {
	return strings.Join(*f, ", ")
}

func (f *multiFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}
