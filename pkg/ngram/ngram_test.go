// Copyright © by Jeff Foley 2017-2025. All rights reserved.
// Use of this source code is governed by Apache 2 LICENSE that can be found in the LICENSE file.
// SPDX-License-Identifier: Apache-2.0

package ngram

import (
	"bytes"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// trainingCorpus is a small held-out set representative of real subdomain naming patterns.
// It is used both for training and for perplexity evaluation.
var trainingCorpus = []string{
	"api", "api-v1", "api-v2", "api-v3",
	"www", "mail", "smtp", "imap", "pop3",
	"dev", "staging", "prod", "uat",
	"us-east-1", "us-west-2", "eu-west-1",
	"k8s", "k8s-prod", "k8s-staging",
	"db", "db01", "db02", "mysql", "postgres",
	"cdn", "assets", "static", "media",
	"auth", "oauth", "sso", "login",
	"app", "app1", "app2", "mobile",
	"admin", "dashboard", "portal",
	"monitor", "grafana", "prometheus",
	"ci", "jenkins", "gitlab", "github",
	"vpn", "proxy", "gateway",
}

// heldOutSet is used only for perplexity measurement (not in training).
var heldOutSet = []string{
	"api-v4", "api-gateway",
	"staging2", "dev2",
	"us-central1",
	"k8s-dev",
	"db03",
	"auth2", "oauth2",
	"app3",
}

// ---- helpers ----------------------------------------------------------------

func trainedModel(t *testing.T) *NgramModel {
	t.Helper()
	m := New(DefaultOrder)
	for _, label := range trainingCorpus {
		m.Train(label)
	}
	return m
}

func seededRNG() *rand.Rand {
	return rand.New(rand.NewSource(42))
}

// ---- New / Train ------------------------------------------------------------

func TestNew(t *testing.T) {
	m := New(4)
	if m.Order != 4 {
		t.Fatalf("want Order=4, got %d", m.Order)
	}
	if m.Version != Version {
		t.Fatalf("want Version=%d, got %d", Version, m.Version)
	}
	if m.Counts == nil || m.Total == nil {
		t.Fatal("Counts or Total is nil after New")
	}
}

func TestTrain_PopulatesCounts(t *testing.T) {
	m := New(DefaultOrder)
	m.Train("api")
	if len(m.Counts) == 0 {
		t.Fatal("Counts is empty after Train(\"api\")")
	}
	if len(m.Total) == 0 {
		t.Fatal("Total is empty after Train(\"api\")")
	}
}

func TestTrain_IgnoresInvalidLabels(t *testing.T) {
	m := New(DefaultOrder)
	before := len(m.Counts)

	m.Train("")             // empty
	m.Train("-bad")         // leading dash
	m.Train("bad-")         // trailing dash
	m.Train("UPPER")        // uppercase — normalised to lower by Train
	m.Train("has space")    // space — invalid character
	m.Train("under_score")  // underscore — invalid DNS char

	// UPPER should be normalised and trained; the rest should be dropped.
	// After training "upper" we expect counts to grow.
	if len(m.Counts) == before {
		// "upper" is valid after ToLower, so at least one context should be added.
		// Re-check with an explicitly lower label.
		t.Errorf("expected Counts to grow after training normalised uppercase label")
	}

	// Verify the truly invalid labels did not add contexts.
	m2 := New(DefaultOrder)
	m2.Train("-bad")
	m2.Train("bad-")
	m2.Train("has space")
	m2.Train("under_score")
	if len(m2.Counts) != 0 {
		t.Errorf("invalid labels should not populate Counts; got %d contexts", len(m2.Counts))
	}
}

func TestTrain_LabelTooLong(t *testing.T) {
	m := New(DefaultOrder)
	long := ""
	for len(long) < MaxLabelLen+1 {
		long += "a"
	}
	m.Train(long)
	if len(m.Counts) != 0 {
		t.Errorf("label longer than %d should be rejected, got %d contexts", MaxLabelLen, len(m.Counts))
	}
}

// ---- Score ------------------------------------------------------------------

func TestScore_TrainedLabelHigherThanUntrained(t *testing.T) {
	m := trainedModel(t)

	// "api" was in the training corpus; "zzz-zzz-zzz" was not.
	scoreKnown := m.Score("api")
	scoreUnknown := m.Score("zzz-zzz-zzz")

	if scoreKnown <= scoreUnknown {
		t.Errorf("known label %q (%.4f) should score higher than unknown %q (%.4f)",
			"api", scoreKnown, "zzz-zzz-zzz", scoreUnknown)
	}
}

func TestScore_InvalidLabelReturnsNegInf(t *testing.T) {
	m := trainedModel(t)
	s := m.Score("-invalid")
	if !math.IsInf(s, -1) {
		t.Errorf("expected -Inf for invalid label, got %f", s)
	}
}

func TestScore_EmptyLabelReturnsNegInf(t *testing.T) {
	m := trainedModel(t)
	s := m.Score("")
	if !math.IsInf(s, -1) {
		t.Errorf("expected -Inf for empty label, got %f", s)
	}
}

func TestScore_RangeIsNonPositive(t *testing.T) {
	m := trainedModel(t)
	for _, label := range trainingCorpus {
		s := m.Score(label)
		if s > 0 {
			t.Errorf("Score(%q) = %f; expected ≤ 0 (log-probability)", label, s)
		}
	}
}

// ---- Generate ---------------------------------------------------------------

func TestGenerate_ReturnsRequestedCount(t *testing.T) {
	m := trainedModel(t)
	rng := seededRNG()
	results := m.Generate("api", 10, rng)
	if len(results) == 0 {
		t.Fatal("Generate returned no candidates")
	}
	if len(results) > 10 {
		t.Errorf("Generate returned %d results, want ≤ 10", len(results))
	}
}

func TestGenerate_AllResultsAreValidLabels(t *testing.T) {
	m := trainedModel(t)
	rng := seededRNG()
	for _, seed := range []string{"api", "db", "k8s", ""} {
		results := m.Generate(seed, 20, rng)
		for _, label := range results {
			if !isValidLabel(label) {
				t.Errorf("Generate(%q) produced invalid label %q", seed, label)
			}
		}
	}
}

func TestGenerate_NoDuplicates(t *testing.T) {
	m := trainedModel(t)
	rng := seededRNG()
	results := m.Generate("api", 30, rng)
	seen := make(map[string]bool)
	for _, label := range results {
		if seen[label] {
			t.Errorf("duplicate label in Generate output: %q", label)
		}
		seen[label] = true
	}
}

func TestGenerate_ZeroReturnsNil(t *testing.T) {
	m := trainedModel(t)
	rng := seededRNG()
	results := m.Generate("api", 0, rng)
	if results != nil {
		t.Errorf("Generate(n=0) should return nil, got %v", results)
	}
}

func TestGenerate_ResultsSortedByDescendingScore(t *testing.T) {
	m := trainedModel(t)
	rng := seededRNG()
	results := m.Generate("", 20, rng)
	for i := 1; i < len(results); i++ {
		si := m.Score(results[i])
		sprev := m.Score(results[i-1])
		if si > sprev {
			t.Errorf("results not sorted: Score(%q)=%.4f > Score(%q)=%.4f at position %d",
				results[i], si, results[i-1], sprev, i)
		}
	}
}

// ---- Reinforce --------------------------------------------------------------

func TestReinforce_PositiveIncreasesScore(t *testing.T) {
	m := trainedModel(t)
	label := "api-v5" // not in training corpus

	before := m.Score(label)
	for i := 0; i < 100; i++ {
		m.Reinforce(label, true, 1)
	}
	after := m.Score(label)

	if after <= before {
		t.Errorf("positive Reinforce should increase Score: before=%.4f after=%.4f", before, after)
	}
}

func TestReinforce_NegativeDecreasesScore(t *testing.T) {
	m := trainedModel(t)
	label := "api"

	before := m.Score(label)
	for i := 0; i < 50; i++ {
		m.Reinforce(label, false, 1)
	}
	after := m.Score(label)

	if after >= before {
		t.Errorf("negative Reinforce should decrease Score: before=%.4f after=%.4f", before, after)
	}
}

func TestReinforce_NegativeNeverUnderflows(t *testing.T) {
	m := New(DefaultOrder)
	m.Train("api")

	// Repeatedly decrement far beyond what's stored — should not panic or wrap.
	for i := 0; i < 10000; i++ {
		m.Reinforce("api", false, 100)
	}
	// Counts should be ≥ 0 (uint32 can't be negative; check Total doesn't wrap).
	for ctx, total := range m.Total {
		if total > 1<<31 { // wrapped uint32 would be very large
			t.Errorf("context %q Total appears to have underflowed: %d", ctx, total)
		}
	}
}

func TestReinforce_EmptyLabelIsNoOp(t *testing.T) {
	m := New(DefaultOrder)
	before := len(m.Counts)
	m.Reinforce("", true, 1)
	if len(m.Counts) != before {
		t.Error("Reinforce on empty label should be a no-op")
	}
}

// ---- Merge ------------------------------------------------------------------

func TestMerge_IncreasesCountsForLearnedLabels(t *testing.T) {
	base := trainedModel(t)

	delta := New(DefaultOrder)
	delta.Train("myservice")
	delta.Train("myservice-v2")

	scoreBefore := base.Score("myservice")
	base.Merge(delta, 1.0)
	scoreAfter := base.Score("myservice")

	if scoreAfter <= scoreBefore {
		t.Errorf("Merge should increase score for learned label: before=%.4f after=%.4f",
			scoreBefore, scoreAfter)
	}
}

func TestMerge_NilOtherIsNoOp(t *testing.T) {
	m := trainedModel(t)
	before := len(m.Counts)
	m.Merge(nil, 0.1)
	if len(m.Counts) != before {
		t.Error("Merge(nil, ...) should be a no-op")
	}
}

func TestMerge_ZeroScaleIsNoOp(t *testing.T) {
	base := trainedModel(t)
	delta := New(DefaultOrder)
	delta.Train("newlabel")

	scoreBefore := base.Score("newlabel")
	base.Merge(delta, 0)
	scoreAfter := base.Score("newlabel")

	if scoreAfter != scoreBefore {
		t.Errorf("Merge with scale=0 should be a no-op: before=%.4f after=%.4f", scoreBefore, scoreAfter)
	}
}

// ---- Save / Load ------------------------------------------------------------

func TestSaveLoad_RoundTrip(t *testing.T) {
	m := trainedModel(t)
	for _, label := range trainingCorpus[:5] {
		m.Reinforce(label, true, 3)
	}

	var buf bytes.Buffer
	// Save to temp file, Load back.
	dir := t.TempDir()
	path := filepath.Join(dir, "model.bin")

	if err := m.Save(path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open saved model: %v", err)
	}
	defer f.Close() //nolint:errcheck

	m2, err := Load(f)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	_ = buf // silence unused warning

	if m2.Order != m.Order {
		t.Errorf("Order mismatch: want %d got %d", m.Order, m2.Order)
	}
	if m2.Version != m.Version {
		t.Errorf("Version mismatch: want %d got %d", m.Version, m2.Version)
	}
	if len(m2.Counts) != len(m.Counts) {
		t.Errorf("Counts size mismatch: want %d got %d", len(m.Counts), len(m2.Counts))
	}

	// Spot-check that scores are preserved.
	for _, label := range trainingCorpus[:5] {
		s1 := m.Score(label)
		s2 := m2.Score(label)
		if math.Abs(s1-s2) > 1e-9 {
			t.Errorf("Score(%q) changed after round-trip: %.6f -> %.6f", label, s1, s2)
		}
	}
}

func TestSave_IsAtomic(t *testing.T) {
	m := trainedModel(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "model.bin")

	// First save creates the file.
	if err := m.Save(path); err != nil {
		t.Fatalf("first Save failed: %v", err)
	}
	// Second save overwrites atomically — no .tmp file should remain.
	if err := m.Save(path); err != nil {
		t.Fatalf("second Save failed: %v", err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Error(".tmp file should not exist after successful atomic Save")
	}
}

func TestLoadFile(t *testing.T) {
	m := trainedModel(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "model.bin")

	if err := m.Save(path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	m2, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile failed: %v", err)
	}
	if m2.Order != m.Order {
		t.Errorf("Order mismatch: want %d got %d", m.Order, m2.Order)
	}
}

func TestLoadFile_NotFound(t *testing.T) {
	_, err := LoadFile("/nonexistent/path/model.bin")
	if err == nil {
		t.Error("LoadFile should return an error for a missing path")
	}
}

// ---- isValidLabel -----------------------------------------------------------

func TestIsValidLabel(t *testing.T) {
	valid := []string{"a", "api", "api-v2", "us-east-1", "k8s", "01", "a1b2c3"}
	for _, l := range valid {
		if !isValidLabel(l) {
			t.Errorf("isValidLabel(%q) = false, want true", l)
		}
	}

	invalid := []string{"", "-bad", "bad-", "UPPER", "has space", "under_score",
		"toolong" + string(make([]byte, MaxLabelLen))}
	for _, l := range invalid {
		if isValidLabel(l) {
			t.Errorf("isValidLabel(%q) = true, want false", l)
		}
	}
}

// ---- Perplexity benchmark ---------------------------------------------------

// TestPerplexity_HeldOut trains on trainingCorpus, then measures mean per-character
// perplexity on heldOutSet. A random (untrained) model has perplexity ≈ vocabSize (38).
// A well-trained model should achieve perplexity well below that on similar patterns.
func TestPerplexity_HeldOut(t *testing.T) {
	m := trainedModel(t)

	var totalLogProb float64
	var totalChars int

	for _, label := range heldOutSet {
		padded := string([]byte{StartToken[0], StartToken[0], StartToken[0]}) + label + EndToken
		vocabSize := float64(len(ValidChars) + 1)

		for i := m.Order - 1; i < len(padded); i++ {
			ctx := padded[i-(m.Order-1) : i]
			next := padded[i]
			cnt := float64(m.Counts[ctx][next]) + 1
			tot := float64(m.Total[ctx]) + vocabSize
			totalLogProb += math.Log2(cnt / tot)
			totalChars++
		}
	}

	if totalChars == 0 {
		t.Fatal("no characters evaluated in perplexity test")
	}

	entropy := -totalLogProb / float64(totalChars) // bits per character
	perplexity := math.Pow(2, entropy)

	t.Logf("held-out perplexity: %.2f (entropy: %.3f bits/char)", perplexity, entropy)

	// A random model has perplexity = vocabSize = 38. The trained model should do
	// significantly better on these DNS-like patterns.
	maxAllowedPerplexity := 30.0
	if perplexity >= maxAllowedPerplexity {
		t.Errorf("perplexity %.2f ≥ %.2f — model is not learning useful patterns",
			perplexity, maxAllowedPerplexity)
	}
}

// BenchmarkTrain measures training throughput.
func BenchmarkTrain(b *testing.B) {
	m := New(DefaultOrder)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Train(trainingCorpus[i%len(trainingCorpus)])
	}
}

// BenchmarkScore measures scoring throughput.
func BenchmarkScore(b *testing.B) {
	m := New(DefaultOrder)
	for _, l := range trainingCorpus {
		m.Train(l)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Score(trainingCorpus[i%len(trainingCorpus)])
	}
}

// BenchmarkGenerate measures generation throughput.
func BenchmarkGenerate(b *testing.B) {
	m := New(DefaultOrder)
	for _, l := range trainingCorpus {
		m.Train(l)
	}
	rng := seededRNG()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Generate("api", 10, rng)
	}
}
