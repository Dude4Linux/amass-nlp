// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

package vocab

import (
	"math"
	"strings"
)

// Differential-frequency vocabulary extraction.
//
// Real subdomain labels are mostly real words and abbreviations whose *mix* varies by locale:
// a German site has impressum/anmeldung/kundenportal far more often than a generic .com does.
// We capture that by comparing each locale group's label frequencies against a global baseline
// (the international gTLDs .com/.net/.org/...). A label's score is the log-odds of its
// in-group frequency versus its baseline frequency; labels that are over-represented in the
// group (positive score) become its weighted vocabulary. Universally common labels (www, mail,
// api) cancel out and are intentionally excluded — those are already covered by brute-force
// wordlists and the character model.

// localeGroup pools several public suffixes into one corpus partition and records the country
// keys under which the resulting vocabulary is emitted. emitKeys lets one corpus serve several
// country codes that share a language (e.g. the German vocabulary is keyed under both "de" and
// Austria's "at"; the Portuguese vocabulary under "pt" and Brazil's "br").
type localeGroup struct {
	name     string
	lang     string
	suffixes []string
	emitKeys []string
}

// localeGroups are the bundled locales. CJK/Cyrillic/Indic naming in DNS appears as
// romanisation (pinyin/romaji/translit), which is captured automatically from the ccTLD
// corpora. India is predominantly English, so its corpus yields English-leaning tokens keyed
// under "in". English-baseline countries (us/gb/au/ca) have no group: their characteristic
// vocabulary *is* the global baseline, so they fall back to the character model in the plugin.
var localeGroups = []localeGroup{
	{name: "de", lang: "de", suffixes: []string{"de", "at"}, emitKeys: []string{"de", "at"}},
	{name: "fr", lang: "fr", suffixes: []string{"fr"}, emitKeys: []string{"fr"}},
	{name: "es", lang: "es", suffixes: []string{"es"}, emitKeys: []string{"es"}},
	{name: "pt", lang: "pt", suffixes: []string{"pt", "br", "com.br"}, emitKeys: []string{"pt", "br"}},
	{name: "jp", lang: "ja", suffixes: []string{"jp", "co.jp", "or.jp", "ne.jp"}, emitKeys: []string{"jp"}},
	{name: "ru", lang: "ru", suffixes: []string{"ru", "su"}, emitKeys: []string{"ru"}},
	{name: "cn", lang: "zh", suffixes: []string{"cn", "com.cn"}, emitKeys: []string{"cn"}},
	{name: "kr", lang: "ko", suffixes: []string{"kr", "co.kr"}, emitKeys: []string{"kr"}},
	{name: "in", lang: "en", suffixes: []string{"in", "co.in"}, emitKeys: []string{"in"}},
}

// baselineSuffixes are the international gTLDs that form the global comparison distribution.
var baselineSuffixes = []string{"com", "net", "org", "info", "biz", "io"}

// knownSuffixes is the hand-curated public-suffix set used to split hosts into subdomain +
// registered domain. It is intentionally limited to the suffixes the extractor classifies
// (group ccTLDs + baseline gTLDs) so the tool needs no public-suffix-list dependency. Longest
// match wins, so multi-label suffixes (co.jp) are listed alongside their parents (jp).
var knownSuffixes = func() map[string]struct{} {
	m := make(map[string]struct{})
	for _, s := range baselineSuffixes {
		m[s] = struct{}{}
	}
	for _, g := range localeGroups {
		for _, s := range g.suffixes {
			m[s] = struct{}{}
		}
	}
	return m
}()

// GlobalKey is the Stats key for the baseline (non-grouped) corpus partition.
const GlobalKey = "_global"

// splitHost splits host into its subdomain labels and public suffix using knownSuffixes
// (longest match). ok is false when host has no recognised suffix, or no subdomain (it is
// itself a registered domain or a bare public suffix). Examples:
//
//	"api.www.example.co.jp" → ["api","www"], "co.jp", true
//	"example.de"            → nil, "", false   (registered domain, no subdomain)
//	"foo.example.test"      → nil, "", false   (unrecognised suffix)
func splitHost(host string) (labels []string, suffix string, ok bool) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return nil, "", false
	}
	parts := strings.Split(host, ".")
	sufStart := -1
	for i := 0; i < len(parts); i++ {
		if _, found := knownSuffixes[strings.Join(parts[i:], ".")]; found {
			sufStart = i
			suffix = strings.Join(parts[i:], ".")
			break
		}
	}
	if sufStart < 0 {
		return nil, "", false
	}
	// The label immediately left of the suffix is the registered name; anything further left
	// is the subdomain. registeredStart < 1 means there is no subdomain to harvest.
	registeredStart := sufStart - 1
	if registeredStart < 1 {
		return nil, "", false
	}
	return parts[:registeredStart], suffix, true
}

// Builder accumulates label frequencies per locale group and for the global baseline, then
// derives a Bundle of locale-characteristic tokens by differential frequency.
type Builder struct {
	groupCounts map[string]map[string]int64 // group name → label → count
	groupTotal  map[string]int64            // group name → total label occurrences
	global      map[string]int64            // baseline label → count
	globalTotal int64
	suffixGroup map[string]string   // public suffix → group name
	baseline    map[string]struct{} // baseline public suffixes
}

// NewBuilder returns a Builder initialised for the bundled locale groups.
func NewBuilder() *Builder {
	b := &Builder{
		groupCounts: make(map[string]map[string]int64),
		groupTotal:  make(map[string]int64),
		global:      make(map[string]int64),
		suffixGroup: make(map[string]string),
		baseline:    make(map[string]struct{}),
	}
	for _, g := range localeGroups {
		b.groupCounts[g.name] = make(map[string]int64)
		for _, s := range g.suffixes {
			b.suffixGroup[s] = g.name
		}
	}
	for _, s := range baselineSuffixes {
		b.baseline[s] = struct{}{}
	}
	return b
}

// Add classifies host and tallies its subdomain labels into the matching locale group and/or
// the global baseline. Hosts without a recognised suffix or subdomain are ignored, as are
// labels that are not useful vocabulary (invalid, punycode, or purely numeric).
func (b *Builder) Add(host string) {
	labels, suffix, ok := splitHost(host)
	if !ok {
		return
	}
	group, inGroup := b.suffixGroup[suffix]
	_, inBaseline := b.baseline[suffix]
	if !inGroup && !inBaseline {
		return
	}
	for _, label := range labels {
		if !usefulToken(label) {
			continue
		}
		if inGroup {
			b.groupCounts[group][label]++
			b.groupTotal[group]++
		}
		if inBaseline {
			b.global[label]++
			b.globalTotal++
		}
	}
}

// BuildOptions configures differential extraction.
type BuildOptions struct {
	// MinCount is the minimum in-group occurrences for a label to be eligible (default 5).
	MinCount int
	// TopN caps the tokens kept per group, by descending score (0 = unlimited).
	TopN int
	// Alpha is the additive-smoothing constant for the log-odds estimate (default 0.5).
	Alpha float64
}

// Build computes the differential-frequency vocabulary and returns a Bundle keyed by country
// code. For each group, a label's score is the smoothed log-odds of its in-group frequency
// versus the global baseline frequency; labels with positive score and at least MinCount
// in-group occurrences are kept, weighted by score. Each group's tokens are emitted under all
// of its country keys.
func (b *Builder) Build(opts BuildOptions) Bundle {
	if opts.MinCount <= 0 {
		opts.MinCount = 5
	}
	if opts.Alpha <= 0 {
		opts.Alpha = 0.5
	}

	// Smoothing vocabulary size: distinct labels across the baseline and all groups.
	vocab := make(map[string]struct{}, len(b.global))
	for l := range b.global {
		vocab[l] = struct{}{}
	}
	for _, m := range b.groupCounts {
		for l := range m {
			vocab[l] = struct{}{}
		}
	}
	v := float64(len(vocab))

	bundle := make(Bundle)
	for _, g := range localeGroups {
		gTotal := float64(b.groupTotal[g.name])
		if gTotal == 0 {
			continue
		}
		baseTotal := float64(b.globalTotal)

		var tokens []WeightedToken
		for label, c := range b.groupCounts[g.name] {
			if c < int64(opts.MinCount) {
				continue
			}
			pg := (float64(c) + opts.Alpha) / (gTotal + opts.Alpha*v)
			pb := (float64(b.global[label]) + opts.Alpha) / (baseTotal + opts.Alpha*v)
			if score := math.Log(pg) - math.Log(pb); score > 0 {
				tokens = append(tokens, WeightedToken{Token: label, Weight: round4(score)})
			}
		}
		if len(tokens) == 0 {
			continue
		}
		SortTokens(tokens)
		if opts.TopN > 0 && len(tokens) > opts.TopN {
			tokens = tokens[:opts.TopN]
		}
		for _, cc := range g.emitKeys {
			cp := make([]WeightedToken, len(tokens))
			copy(cp, tokens)
			key := ccKey(cc)
			bundle[key] = LocaleVocab{Country: key, Lang: g.lang, Tokens: cp}
		}
	}
	return bundle
}

// GroupStat summarises a corpus partition.
type GroupStat struct {
	Distinct int   // distinct useful labels observed
	Total    int64 // total label occurrences
}

// Stats reports per-group label coverage plus the global baseline under GlobalKey. It is
// intended for operator/CI logging to confirm corpus coverage before a bundle is published.
func (b *Builder) Stats() map[string]GroupStat {
	out := make(map[string]GroupStat, len(b.groupCounts)+1)
	for name, m := range b.groupCounts {
		out[name] = GroupStat{Distinct: len(m), Total: b.groupTotal[name]}
	}
	out[GlobalKey] = GroupStat{Distinct: len(b.global), Total: b.globalTotal}
	return out
}

// usefulToken reports whether label is worth keeping as a vocabulary token: a valid RFC-1123
// DNS label that is neither punycode (xn--…) nor purely numeric (the character model and the
// alteration plugin already cover digit variants).
func usefulToken(label string) bool {
	if !isValidLabel(label) || strings.HasPrefix(label, "xn--") || isAllDigits(label) {
		return false
	}
	return true
}

// isValidLabel reports whether label is a non-empty RFC-1123 DNS label ([a-z0-9-], not
// leading/trailing '-', ≤ 63 chars). DNS labels are ASCII, so byte iteration is correct.
func isValidLabel(label string) bool {
	if label == "" || len(label) > 63 {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		ch := label[i]
		switch {
		case 'a' <= ch && ch <= 'z':
		case '0' <= ch && ch <= '9':
		case ch == '-':
		default:
			return false
		}
	}
	return true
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

// round4 rounds x to four decimal places to keep serialised weights compact and stable.
func round4(x float64) float64 {
	return math.Round(x*1e4) / 1e4
}
