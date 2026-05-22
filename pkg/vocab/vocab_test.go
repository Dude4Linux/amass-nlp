// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

package vocab

import (
	"bytes"
	"encoding/gob"
	"path/filepath"
	"reflect"
	"testing"
)

func sampleBundle() Bundle {
	return Bundle{
		"de": {
			Country: "de",
			Lang:    "de",
			Tokens: []WeightedToken{
				{Token: "kundenportal", Weight: 3.1},
				{Token: "anmeldung", Weight: 2.4},
			},
		},
		"jp": {
			Country: "jp",
			Lang:    "ja",
			Tokens: []WeightedToken{
				{Token: "saiyo", Weight: 1.8},
			},
		},
	}
}

func TestBundleRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nlp_vocab.bin")

	want := sampleBundle()
	if err := SaveBundle(path, want); err != nil {
		t.Fatalf("SaveBundle: %v", err)
	}

	got, err := LoadBundleFile(path)
	if err != nil {
		t.Fatalf("LoadBundleFile: %v", err)
	}
	if !reflect.DeepEqual(map[string]LocaleVocab(want), map[string]LocaleVocab(got)) {
		t.Fatalf("round-trip mismatch:\n want %+v\n got  %+v", want, got)
	}
}

// TestBundleKeysNormalised confirms SaveBundle lower-cases country-code keys so they match
// the plugin's lower-cased store keys.
func TestBundleKeysNormalised(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nlp_vocab.bin")

	b := Bundle{"DE": {Country: "DE", Lang: "de", Tokens: []WeightedToken{{Token: "test", Weight: 1}}}}
	if err := SaveBundle(path, b); err != nil {
		t.Fatalf("SaveBundle: %v", err)
	}
	got, err := LoadBundleFile(path)
	if err != nil {
		t.Fatalf("LoadBundleFile: %v", err)
	}
	if _, ok := got["de"]; !ok {
		t.Fatalf("expected lower-cased key %q in bundle, got keys %v", "de", keysOf(got))
	}
	if _, ok := got["DE"]; ok {
		t.Fatalf("unexpected upper-cased key %q in bundle", "DE")
	}
}

// TestBundleWireFormatIsMap is the cross-repo contract guard: a Bundle written here must
// decode into a plain map[string]LocaleVocab, which is exactly what the amass plugin's
// loader (decodeVocabBundle) does. gob matches struct fields by name, so this also pins the
// field-name compatibility (Token/Weight/Country/Lang/Tokens).
func TestBundleWireFormatIsMap(t *testing.T) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(map[string]LocaleVocab(sampleBundle())); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var plain map[string]LocaleVocab
	if err := gob.NewDecoder(&buf).Decode(&plain); err != nil {
		t.Fatalf("decode into plain map: %v", err)
	}
	if len(plain) != 2 || plain["de"].Tokens[0].Token != "kundenportal" {
		t.Fatalf("unexpected decoded bundle: %+v", plain)
	}
}

func TestLocaleRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nlp_vocab_fr.bin")

	want := LocaleVocab{
		Country: "fr",
		Lang:    "fr",
		Tokens: []WeightedToken{
			{Token: "connexion", Weight: 2.0},
			{Token: "recrutement", Weight: 1.5},
		},
	}
	if err := SaveLocale(path, want); err != nil {
		t.Fatalf("SaveLocale: %v", err)
	}
	got, err := LoadLocaleFile(path)
	if err != nil {
		t.Fatalf("LoadLocaleFile: %v", err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("round-trip mismatch:\n want %+v\n got  %+v", want, got)
	}
}

func TestSortTokens(t *testing.T) {
	tokens := []WeightedToken{
		{Token: "b", Weight: 1.0},
		{Token: "a", Weight: 1.0}, // tie with "b" → "a" first
		{Token: "c", Weight: 5.0}, // heaviest → first overall
	}
	SortTokens(tokens)
	want := []string{"c", "a", "b"}
	for i, w := range want {
		if tokens[i].Token != w {
			t.Fatalf("position %d: want %q, got %q (full: %+v)", i, w, tokens[i].Token, tokens)
		}
	}
}

func TestSaveBundleSortsTokens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nlp_vocab.bin")

	b := Bundle{"de": {Country: "de", Lang: "de", Tokens: []WeightedToken{
		{Token: "low", Weight: 0.5},
		{Token: "high", Weight: 9.0},
	}}}
	if err := SaveBundle(path, b); err != nil {
		t.Fatalf("SaveBundle: %v", err)
	}
	got, err := LoadBundleFile(path)
	if err != nil {
		t.Fatalf("LoadBundleFile: %v", err)
	}
	if got["de"].Tokens[0].Token != "high" {
		t.Fatalf("expected heaviest token first, got %+v", got["de"].Tokens)
	}
}

func TestLoadBundleFileMissing(t *testing.T) {
	if _, err := LoadBundleFile(filepath.Join(t.TempDir(), "nope.bin")); err == nil {
		t.Fatal("expected error loading missing bundle file")
	}
}

func TestLoadLocaleFileMissing(t *testing.T) {
	if _, err := LoadLocaleFile(filepath.Join(t.TempDir(), "nope.bin")); err == nil {
		t.Fatal("expected error loading missing locale file")
	}
}

func keysOf(b Bundle) []string {
	out := make([]string, 0, len(b))
	for k := range b {
		out = append(out, k)
	}
	return out
}
