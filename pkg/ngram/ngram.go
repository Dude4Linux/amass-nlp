// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

// Package ngram provides a character-level n-gram language model for subdomain name generation.
// It uses a Markov chain over the DNS label character set ([a-z0-9-]) to learn and generate
// plausible subdomain label candidates.
package ngram

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"strings"
)

const (
	// DefaultOrder is the n-gram order (context window = Order-1 characters).
	DefaultOrder = 4

	// StartToken marks the beginning of a label.
	StartToken = "\x00"

	// EndToken marks the end of a label.
	EndToken = "\x01"

	// ValidChars is the DNS label character set per RFC 1123.
	ValidChars = "abcdefghijklmnopqrstuvwxyz0123456789-"

	// MaxLabelLen is the maximum length of a DNS label per RFC 1035.
	MaxLabelLen = 63

	// Version is used for forward-compatibility checking.
	Version = 1
)

// NgramModel is a character-level n-gram language model stored as a sparse map.
// It is safe to read concurrently, but Reinforce and Save must be called with
// external synchronisation if used from multiple goroutines.
type NgramModel struct {
	Order   int                        // n-gram order (typically 4)
	Counts  map[string]map[byte]uint32 // context (Order-1 chars) → next char → count
	Total   map[string]uint32          // context → total observations
	Version int                        // codec version
}

// New returns an empty NgramModel with the given order.
func New(order int) *NgramModel {
	return &NgramModel{
		Order:   order,
		Counts:  make(map[string]map[byte]uint32),
		Total:   make(map[string]uint32),
		Version: Version,
	}
}

// Train ingests a hostname label (e.g. "api-v2") and updates the model counts.
// Call this for every label extracted from training hostnames.
func (m *NgramModel) Train(label string) {
	label = strings.ToLower(strings.TrimSpace(label))
	if !isValidLabel(label) {
		return
	}

	// Pad label with start tokens so the first real character has a full context.
	padded := strings.Repeat(StartToken, m.Order-1) + label + EndToken

	for i := m.Order - 1; i < len(padded); i++ {
		ctx := padded[i-(m.Order-1) : i]
		next := padded[i]

		if m.Counts[ctx] == nil {
			m.Counts[ctx] = make(map[byte]uint32)
		}
		m.Counts[ctx][next]++
		m.Total[ctx]++
	}
}

// Score returns the mean log-probability (base e) per character for the given label.
// Lower (more negative) scores indicate less likely labels; 0 is returned on error.
func (m *NgramModel) Score(label string) float64 {
	label = strings.ToLower(strings.TrimSpace(label))
	if !isValidLabel(label) {
		return math.Inf(-1)
	}

	padded := strings.Repeat(StartToken, m.Order-1) + label + EndToken
	vocabSize := float64(len(ValidChars) + 1) // +1 for EndToken

	var total float64
	count := 0
	for i := m.Order - 1; i < len(padded); i++ {
		ctx := padded[i-(m.Order-1) : i]
		next := padded[i]

		// Laplace smoothing: (count + 1) / (total + vocabSize)
		ctxCount := float64(m.Counts[ctx][next]) + 1
		ctxTotal := float64(m.Total[ctx]) + vocabSize
		total += math.Log(ctxCount / ctxTotal)
		count++
	}

	if count == 0 {
		return math.Inf(-1)
	}
	return total / float64(count)
}

// Generate produces up to n candidate labels by sampling from the model.
// seed is used as the initial context (e.g. the last Order-1 chars of a known label).
// If seed is empty the model generates from scratch.
// Returns a deduplicated slice of valid RFC-1123 DNS labels, ranked by descending score.
func (m *NgramModel) Generate(seed string, n int, rng *rand.Rand) []string {
	if n <= 0 {
		return nil
	}
	// Hard cap prevents excessive allocation from untrusted callers.
	if n > 1000 {
		n = 1000
	}

	// We generate 5× candidates and then take the top n after scoring.
	generated := make(map[string]bool)
	attempts := n * 5
	if attempts < 50 {
		attempts = 50
	}

	vocabSize := float64(len(ValidChars) + 1)

	for i := 0; i < attempts && len(generated) < n*3; i++ {
		label := m.sampleLabel(seed, rng, vocabSize)
		if label != "" && isValidLabel(label) && label != seed {
			generated[label] = true
		}
	}

	// Score and sort
	type scored struct {
		label string
		score float64
	}
	var candidates []scored
	for label := range generated {
		candidates = append(candidates, scored{label, m.Score(label)})
	}
	// Simple insertion sort (n is small — typically ≤ 250)
	for i := 1; i < len(candidates); i++ {
		for j := i; j > 0 && candidates[j].score > candidates[j-1].score; j-- {
			candidates[j], candidates[j-1] = candidates[j-1], candidates[j]
		}
	}

	results := make([]string, 0, n)
	for _, c := range candidates {
		if len(results) >= n {
			break
		}
		results = append(results, c.label)
	}
	return results
}

// sampleLabel samples one label from the model starting from seed.
func (m *NgramModel) sampleLabel(seed string, rng *rand.Rand, vocabSize float64) string {
	// Build the alphabet: valid chars + end token
	alphabet := []byte(ValidChars)
	alphabet = append(alphabet, EndToken[0])

	// Build the initial context
	pad := strings.Repeat(StartToken, m.Order-1)
	var ctx string
	if len(seed) >= m.Order-1 {
		ctx = seed[len(seed)-(m.Order-1):]
	} else {
		ctx = (pad + seed)[len(pad+seed)-(m.Order-1):]
	}

	var buf []byte
	if seed != "" {
		buf = []byte(seed)
	}

	for len(buf) < MaxLabelLen+m.Order {
		// Compute smoothed distribution over alphabet
		probs := make([]float64, len(alphabet))
		var sum float64
		for idx, ch := range alphabet {
			cnt := float64(m.Counts[ctx][ch]) + 1
			total := float64(m.Total[ctx]) + vocabSize
			probs[idx] = cnt / total
			sum += probs[idx]
		}

		// Sample
		r := rng.Float64() * sum
		var cumul float64
		chosen := alphabet[len(alphabet)-1] // default: EndToken
		for idx, p := range probs {
			cumul += p
			if r <= cumul {
				chosen = alphabet[idx]
				break
			}
		}

		if chosen == EndToken[0] {
			break
		}
		buf = append(buf, chosen)

		// Advance context
		newCtx := ctx[1:] + string(chosen)
		ctx = newCtx
	}

	label := strings.TrimPrefix(string(buf), seed)
	if seed != "" {
		label = string(buf)
	}
	return label
}

// Reinforce updates the model counts based on feedback.
// If positive is true the n-grams in the label are incremented (good candidate was confirmed).
// If positive is false the n-grams are decremented (structural invalidity signal).
// weight is the multiplier applied to the increment/decrement (e.g. learnRate * 10).
// Callers must hold an exclusive lock if Reinforce is called concurrently with itself,
// Score, Generate, or Save on the same model instance.
func (m *NgramModel) Reinforce(label string, positive bool, weight uint32) {
	label = strings.ToLower(strings.TrimSpace(label))
	if label == "" {
		return
	}

	padded := strings.Repeat(StartToken, m.Order-1) + label + EndToken

	for i := m.Order - 1; i < len(padded); i++ {
		ctx := padded[i-(m.Order-1) : i]
		next := padded[i]

		if positive {
			if m.Counts[ctx] == nil {
				m.Counts[ctx] = make(map[byte]uint32)
			}
			// Saturating add: prevent uint32 wrap-around on repeated reinforcement.
			const maxUint32 = ^uint32(0)
			if m.Counts[ctx][next] <= maxUint32-weight {
				m.Counts[ctx][next] += weight
			} else {
				m.Counts[ctx][next] = maxUint32
			}
			if m.Total[ctx] <= maxUint32-weight {
				m.Total[ctx] += weight
			} else {
				m.Total[ctx] = maxUint32
			}
		} else {
			// Decrement but never below zero
			if m.Counts[ctx] != nil && m.Counts[ctx][next] > weight {
				m.Counts[ctx][next] -= weight
				if m.Total[ctx] > weight {
					m.Total[ctx] -= weight
				}
			}
		}
	}
}

// Merge adds the counts from other into m, scaling other's counts by scale (e.g. 0.1).
// This is used to merge the user's learned delta into the base model at startup.
func (m *NgramModel) Merge(other *NgramModel, scale float64) {
	if other == nil || scale <= 0 {
		return
	}

	for ctx, charMap := range other.Counts {
		if m.Counts[ctx] == nil {
			m.Counts[ctx] = make(map[byte]uint32)
		}
		for ch, cnt := range charMap {
			delta := uint32(float64(cnt) * scale)
			if delta == 0 {
				delta = 1
			}
			m.Counts[ctx][ch] += delta
			m.Total[ctx] += delta
		}
	}
}

// Save serialises the model to path using gob encoding.
// The write is atomic: data is written to path+".tmp" then renamed.
func (m *NgramModel) Save(path string) error {
	var buf bytes.Buffer

	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(m); err != nil {
		return fmt.Errorf("ngram: encode failed: %w", err)
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("ngram: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("ngram: rename %s -> %s: %w", tmp, path, err)
	}
	return nil
}

// Load deserialises a model from a reader (file or embedded bytes).
func Load(r io.Reader) (*NgramModel, error) {
	m := &NgramModel{}
	dec := gob.NewDecoder(r)
	if err := dec.Decode(m); err != nil {
		return nil, fmt.Errorf("ngram: decode failed: %w", err)
	}
	// Validate Order is in a sane range before using it as a key-length constraint.
	if m.Order < 1 || m.Order > 20 {
		return nil, fmt.Errorf("ngram: invalid order %d in model file", m.Order)
	}
	if m.Counts == nil {
		m.Counts = make(map[string]map[byte]uint32)
	}
	if m.Total == nil {
		m.Total = make(map[string]uint32)
	}
	// Validate all context key lengths match Order-1 to detect corrupt/crafted files.
	ctxLen := m.Order - 1
	for ctx := range m.Counts {
		if len(ctx) != ctxLen {
			return nil, fmt.Errorf("ngram: corrupt model: context key length %d, expected %d", len(ctx), ctxLen)
		}
	}
	return m, nil
}

// LoadFile is a convenience wrapper that opens path and calls Load.
func LoadFile(path string) (*NgramModel, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck
	return Load(f)
}

// isValidLabel reports whether label is a non-empty RFC-1123 DNS label.
func isValidLabel(label string) bool {
	if label == "" || len(label) > MaxLabelLen {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	// Use byte iteration: DNS labels are ASCII-only per RFC 1123.
	// unicode.IsLower/IsDigit would accept non-ASCII code points.
	for i := 0; i < len(label); i++ {
		ch := label[i]
		if !('a' <= ch && ch <= 'z') && !('0' <= ch && ch <= '9') && ch != '-' {
			return false
		}
	}
	return true
}
