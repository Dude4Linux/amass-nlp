// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

package vocab

import (
	"reflect"
	"testing"
)

func TestSplitHost(t *testing.T) {
	cases := []struct {
		host   string
		labels []string
		suffix string
		ok     bool
	}{
		{"www.example.com", []string{"www"}, "com", true},
		{"api.www.example.com", []string{"api", "www"}, "com", true},
		{"api.example.co.jp", []string{"api"}, "co.jp", true}, // longest match beats "jp"
		{"www.example.jp", []string{"www"}, "jp", true},
		{"sub.example.com.br", []string{"sub"}, "com.br", true},
		{"example.de", nil, "", false},                   // registered domain, no subdomain
		{"example.com", nil, "", false},                  // registered domain, no subdomain
		{"co.jp", nil, "", false},                        // bare public suffix
		{"foo.example.test", nil, "", false},             // unrecognised suffix
		{"WWW.Example.DE", []string{"www"}, "de", true},  // case-insensitive
		{"www.example.de.", []string{"www"}, "de", true}, // trailing dot
		{"", nil, "", false},
	}
	for _, c := range cases {
		labels, suffix, ok := splitHost(c.host)
		if ok != c.ok || suffix != c.suffix || !reflect.DeepEqual(labels, c.labels) {
			t.Errorf("splitHost(%q) = (%v, %q, %v), want (%v, %q, %v)",
				c.host, labels, suffix, ok, c.labels, c.suffix, c.ok)
		}
	}
}

func TestUsefulToken(t *testing.T) {
	for _, c := range []struct {
		label string
		want  bool
	}{
		{"kundenportal", true},
		{"api-v2", true},
		{"www", true},
		{"", false},
		{"123", false},      // purely numeric
		{"xn--p1ai", false}, // punycode
		{"-bad", false},     // leading hyphen
		{"bad-", false},     // trailing hyphen
		{"UPPER", false},    // not lower-cased (caller lower-cases first; defensive)
	} {
		if got := usefulToken(c.label); got != c.want {
			t.Errorf("usefulToken(%q) = %v, want %v", c.label, got, c.want)
		}
	}
}

func addN(b *Builder, host string, n int) {
	for i := 0; i < n; i++ {
		b.Add(host)
	}
}

func TestBuilderStats(t *testing.T) {
	b := NewBuilder()
	addN(b, "impressum.example.de", 3)
	addN(b, "www.example.de", 2)
	addN(b, "www.example.com", 5)
	b.Add("example.de")       // no subdomain → ignored
	b.Add("foo.example.test") // unknown suffix → ignored
	b.Add("123.example.de")   // numeric label → ignored

	stats := b.Stats()
	if got := stats["de"]; got.Distinct != 2 || got.Total != 5 {
		t.Errorf("de stats = %+v, want {Distinct:2 Total:5}", got)
	}
	if got := stats[GlobalKey]; got.Distinct != 1 || got.Total != 5 {
		t.Errorf("global stats = %+v, want {Distinct:1 Total:5}", got)
	}
}

// TestBuildDifferential verifies that a locale-characteristic label (present in the ccTLD but
// absent from the baseline) is kept, while a universally common label (proportionally present
// in both) cancels out and is dropped.
func TestBuildDifferential(t *testing.T) {
	b := NewBuilder()
	addN(b, "impressum.example.de", 10) // German-specific
	addN(b, "www.example.de", 10)       // universal
	addN(b, "www.example.com", 10)      // baseline establishes "www" as common

	bundle := b.Build(BuildOptions{MinCount: 2, Alpha: 0.5})

	de, ok := bundle["de"]
	if !ok {
		t.Fatal("expected a 'de' vocabulary in the bundle")
	}
	if !hasToken(de.Tokens, "impressum") {
		t.Errorf("expected 'impressum' in de vocab, got %v", tokenNames(de.Tokens))
	}
	if hasToken(de.Tokens, "www") {
		t.Errorf("'www' should cancel against the baseline and be excluded, got %v", tokenNames(de.Tokens))
	}
	if de.Lang != "de" || de.Country != "de" {
		t.Errorf("de vocab metadata = {Country:%q Lang:%q}, want de/de", de.Country, de.Lang)
	}
}

// TestBuildEmitKeys verifies one corpus is emitted under every country key of its group
// (German under de+at; Portuguese under pt+br).
func TestBuildEmitKeys(t *testing.T) {
	b := NewBuilder()
	addN(b, "impressum.example.de", 10)
	addN(b, "entrar.example.pt", 10)
	addN(b, "www.example.com", 10)

	bundle := b.Build(BuildOptions{MinCount: 2})

	if !reflect.DeepEqual(bundle["de"].Tokens, bundle["at"].Tokens) {
		t.Errorf("at vocab should equal de vocab (shared corpus); de=%v at=%v",
			tokenNames(bundle["de"].Tokens), tokenNames(bundle["at"].Tokens))
	}
	if bundle["at"].Country != "at" || bundle["at"].Lang != "de" {
		t.Errorf("at metadata = {Country:%q Lang:%q}, want at/de", bundle["at"].Country, bundle["at"].Lang)
	}
	if _, ok := bundle["pt"]; !ok {
		t.Error("expected 'pt' vocab")
	}
	if _, ok := bundle["br"]; !ok {
		t.Error("expected 'br' vocab (Brazil shares the Portuguese corpus)")
	}
}

func TestBuildMinCount(t *testing.T) {
	b := NewBuilder()
	addN(b, "rare.example.de", 2) // below MinCount
	addN(b, "common.example.de", 8)
	addN(b, "www.example.com", 10)

	bundle := b.Build(BuildOptions{MinCount: 5})
	de := bundle["de"]
	if hasToken(de.Tokens, "rare") {
		t.Errorf("'rare' (count 2) should be filtered by MinCount=5, got %v", tokenNames(de.Tokens))
	}
	if !hasToken(de.Tokens, "common") {
		t.Errorf("'common' (count 8) should pass MinCount=5, got %v", tokenNames(de.Tokens))
	}
}

func TestBuildEmptyCorpus(t *testing.T) {
	b := NewBuilder()
	if bundle := b.Build(BuildOptions{}); len(bundle) != 0 {
		t.Errorf("empty corpus should yield empty bundle, got %v", bundle)
	}
}

func hasToken(tokens []WeightedToken, want string) bool {
	for _, t := range tokens {
		if t.Token == want {
			return true
		}
	}
	return false
}

func tokenNames(tokens []WeightedToken) []string {
	out := make([]string, len(tokens))
	for i, t := range tokens {
		out[i] = t.Token
	}
	return out
}
