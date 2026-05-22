// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// Package vocab defines the locale-conditioned subdomain vocabulary format shared between
// the amass-nlp training tools and the OWASP Amass NLP plugin. A vocabulary supplies
// actual locale-characteristic DNS label tokens (e.g. German "kundenportal", Japanese
// romaji "saiyo") that the plugin injects into candidate generation alongside its
// character model.
//
// The on-disk format is gob. The exported field names here MUST stay identical to the
// matching types in the amass plugin (engine/plugins/nlp/vocab.go), because gob matches
// struct fields by name across packages: WeightedToken{Token,Weight},
// LocaleVocab{Country,Lang,Tokens}, and a bundle encoded as map[string]LocaleVocab keyed
// by ISO 3166-1 alpha-2 country code.
package vocab

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// WeightedToken is a vocabulary entry: a DNS label token and its relative selection
// weight within a locale. Higher weight = more locale-characteristic (the training-side
// differential-frequency score).
type WeightedToken struct {
	Token  string
	Weight float64
}

// LocaleVocab is the vocabulary for one country: a set of weighted tokens tagged with the
// country (ISO 3166-1 alpha-2) and primary language. The corpus is partitioned by country;
// the language tag is informational.
type LocaleVocab struct {
	Country string
	Lang    string
	Tokens  []WeightedToken
}

// Bundle is the shipped multi-locale vocabulary: country code → vocabulary. Its underlying
// type is the bare map the plugin decodes, so a Bundle gob-encodes identically to a plain
// map[string]LocaleVocab and the two interoperate across repos.
type Bundle map[string]LocaleVocab

// SortTokens orders tokens by descending weight, breaking ties by token ascending, so that
// serialised vocabularies are deterministic (reproducible CI artifacts, stable tests).
func SortTokens(tokens []WeightedToken) {
	sort.Slice(tokens, func(i, j int) bool {
		if tokens[i].Weight != tokens[j].Weight {
			return tokens[i].Weight > tokens[j].Weight
		}
		return tokens[i].Token < tokens[j].Token
	})
}

// SaveBundle serialises a bundle to path atomically (write path+".tmp", then rename).
// Country-code keys are normalised (lower-cased) to match how the plugin keys its store,
// and each locale's tokens are sorted for deterministic output.
func SaveBundle(path string, b Bundle) error {
	out := make(map[string]LocaleVocab, len(b))
	for cc, lv := range b {
		SortTokens(lv.Tokens)
		out[ccKey(cc)] = lv
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(out); err != nil {
		return fmt.Errorf("vocab: encode bundle: %w", err)
	}
	return atomicWrite(path, buf.Bytes())
}

// LoadBundle deserialises a bundle from r.
func LoadBundle(r io.Reader) (Bundle, error) {
	var m map[string]LocaleVocab
	if err := gob.NewDecoder(r).Decode(&m); err != nil {
		return nil, fmt.Errorf("vocab: decode bundle: %w", err)
	}
	return Bundle(m), nil
}

// LoadBundleFile opens path and calls LoadBundle.
func LoadBundleFile(path string) (Bundle, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck
	return LoadBundle(f)
}

// SaveLocale serialises a single LocaleVocab to path atomically. This is the per-country
// file format (nlp_vocab_<cc>.bin) the plugin merges over the bundle. Tokens are sorted in
// place first for deterministic output.
func SaveLocale(path string, lv LocaleVocab) error {
	SortTokens(lv.Tokens)
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(lv); err != nil {
		return fmt.Errorf("vocab: encode locale %q: %w", lv.Country, err)
	}
	return atomicWrite(path, buf.Bytes())
}

// LoadLocale deserialises a single LocaleVocab from r.
func LoadLocale(r io.Reader) (LocaleVocab, error) {
	var lv LocaleVocab
	if err := gob.NewDecoder(r).Decode(&lv); err != nil {
		return LocaleVocab{}, fmt.Errorf("vocab: decode locale: %w", err)
	}
	return lv, nil
}

// LoadLocaleFile opens path and calls LoadLocale.
func LoadLocaleFile(path string) (LocaleVocab, error) {
	f, err := os.Open(path)
	if err != nil {
		return LocaleVocab{}, err
	}
	defer f.Close() //nolint:errcheck
	return LoadLocale(f)
}

// atomicWrite writes data to path via a temporary file and rename.
func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("vocab: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("vocab: rename %s -> %s: %w", tmp, path, err)
	}
	return nil
}

// ccKey normalises a country code for use as a bundle key (lower-case, trimmed).
func ccKey(cc string) string {
	return strings.ToLower(strings.TrimSpace(cc))
}
