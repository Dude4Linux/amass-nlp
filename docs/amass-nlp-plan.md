# Plan: NLP-Based Domain Name Generation for OWASP Amass

## Context

Amass's current subdomain generation relies on a static 1,907-entry brute-force wordlist
(`resources/namelist.txt`) and six deterministic mutation rules in
`engine/plugins/brute/alterations.go` (flipWords, flipNumbers, appendNumbers, addPrefixWords,
addSuffixWords, fuzzyLabelSearches). There is no statistical or learned component.

bbot's practical advantage over amass is primarily wordlist scale (millions of entries vs. 1,907)
and passive API breadth—not any ML advantage. No production subdomain discovery tool as of early
2026 uses ML/NLP for candidate generation. This is a genuine gap.

The plan introduces a character-level n-gram language model that:
- Ships pretrained with amass (small binary, no training data included)
- Generates candidate subdomain names probabilistically, ranked by learned likelihood
- Updates its weights in real time from DNS resolution feedback (positive: resolved; negative: structural invalidity)
- Persists learned weights across sessions so the model improves with use
- Separates locally-learned knowledge from CI-distributed community knowledge, weighting local higher
- Optionally contributes local learned patterns back to the community model (operator opt-in)
- Is implemented entirely in pure Go to preserve `CGO_ENABLED=0` and maximise maintainer reviewability

---

## Architecture Overview

```
┌─────────────────────────────────────────┐     ┌─────────────────────────────────────────┐
│  owasp-amass/amass  (existing repo)     │     │  owasp-amass/amass-nlp  (new repo)      │
│                                         │     │                                         │
│  engine/plugins/nlp/                    │     │  cmd/train/main.go                      │
│    plugin.go   ← FQDN generator         │     │  cmd/mkdelta/main.go  (new - prev model)│
│    model.go    ← three-layer inference  │◄────│  cmd/aggregate/main.go (merge contribs) │
│    feedback.go ← DNS result listener    │     │  pkg/ngram/ngram.go  (model codec)      │
│    persist.go  ← cross-session weights  │     │                                         │
│    sync.go     ← fetch CI deltas        │────►│  CI: trains on SecLists+Tranco+crt.sh   │
│    contribute.go ← upload learned delta │     │       aggregates operator contributions  │
│                                         │     │  Publishes nlp_model.bin + delta as     │
│  resources/nlp_model.bin  (base model)  │     │  GH Release assets                      │
│  ~/.config/amass/nlp_ci_patch.bin       │     │                                         │
│    (CI community delta, replaceable)    │     │  contributions/ release tag             │
│  ~/.config/amass/nlp_learned.bin        │     │    ← scrubbed operator deltas land here │
│    (local knowledge, never replaced)    │     └─────────────────────────────────────────┘
│  ~/.config/amass/nlp_state.json         │
│    (sync/contribution state tracking)   │
└─────────────────────────────────────────┘
```

---

## Three-Layer Model

At startup the effective model is composed of three sources with independent weights:

```
effective = base_model                          (shipped with binary, read-only)
          + NLPLearnRateCI   × nlp_ci_patch.bin  (community/CI signal, replaced on sync)
          + NLPLearnRateUser × nlp_learned.bin   (local knowledge, dominant, never replaced)
```

**Why separate layers matter:** locally learned naming conventions (e.g. the specific `-prod-iad1`
patterns of an organisation being enumerated) must outweigh generic internet-wide patterns from
CI training. Because the two sources are in separate files, independent learn rates are always
honoured — `NLPLearnRateUser > NLPLearnRateCI` holds regardless of how many CI syncs or
enumeration sessions have occurred. Co-mingling them into one file (as earlier options did)
would permanently destroy the ability to re-weight.

**Recommended defaults:**

| Parameter | Default | Rationale |
|---|---|---|
| `NLPLearnRateUser` | 0.5 | Local naming conventions dominate |
| `NLPLearnRateCI` | 0.05 | Community patterns are background signal |

---

## Model Design: Character 4-gram Markov Chain

### Why 4-gram
- **Vocabulary**: `[a-z0-9-]` = 37 symbols
- **Context length**: 3 preceding characters → 37³ = 50,653 possible contexts
- **Dense storage**: 50,653 × 37 × 4 bytes ≈ 7.5 MB (acceptable for a shipped resource)
- **Sparse storage** (map-based, only observed contexts): approximately 2–3 MB for real-world training data
- Captures patterns like `api-v{N}`, `-prod`, `us-east`, `k8s-` without needing a full transformer
- Inference is microseconds per candidate; no external dependencies

### Model file format
Simple Go `encoding/gob`-serialised struct (identical in both repos):
```go
type NgramModel struct {
    Order   int                         // 4
    Counts  map[string]map[byte]uint32  // context → next-char → count
    Total   map[string]uint32           // context → total observations
    Version int                         // for forward compatibility
}
```

All four model files (`nlp_model.bin`, `nlp_ci_patch.bin`, `nlp_learned.bin`, and contribution
deltas) use this same format. A delta file contains only the marginal counts — the difference
between the new model and the previous one, clamped at zero.

### Generation algorithm
1. Extract the subdomain label from the incoming FQDN (e.g. `api` from `api.example.com`)
2. Seed the generator with the label's trailing (order−1) characters as initial context
3. Sample next character from `P(char | context)` (Laplace-smoothed counts from merged model)
4. Repeat until end-of-label token or max label length (63 chars); produce M raw candidates
5. Validate each candidate against RFC 1123 DNS label rules; discard invalid
6. Score candidates by sum of log-probabilities; return top N (configurable, default 50)
7. Emit each as a full FQDN by appending the parent domain

### Online learning (positive/negative feedback)
- **Positive signal**: a FQDN previously emitted by this plugin is later seen with a DNS A, AAAA,
  or CNAME record → increment n-gram counts in `nlp_learned.bin` for every n-gram in that label
- **Negative signal**: a candidate generated by the model fails RFC 1123 / DNS label syntax
  validation → decrement counts in `nlp_learned.bin` (suppresses similar structural patterns)
- **No signal for NXDOMAIN**: a syntactically valid name that simply does not resolve is neutral —
  it may become active in the future; the model is never penalised for suggesting it
- `nlp_learned.bin` is written at session end, on SIGTERM, and every 5 minutes during long runs

> **Design rationale**: separating structural invalidity (a real error the model produced)
> from non-existence (a valid guess that happens to be inactive) keeps the model from converging
> on only currently-known names and preserves its ability to predict future or obscure infrastructure.

---

## Sync: Fetching CI Deltas

The sync operation updates `nlp_ci_patch.bin` with the latest community training increments
without touching `nlp_learned.bin` or the shipped base model.

```
--nlp-sync flow:
  1. Read ~/.config/amass/nlp_state.json → { "last_sync": "2026-02-01", "applied": [...] }
  2. Fetch GitHub Releases API for owasp-amass/amass-nlp
  3. Find nlp_delta_YYYYMMDD.bin assets newer than last_sync, not in applied list
  4. For each (in date order): merge into nlp_ci_patch.bin at NLPLearnRateCI
  5. Record applied delta tags in nlp_state.json
  6. If NLPShareLearned == true: run contribution flow (see below)
```

Merging is additive and idempotent per delta tag: applying the same delta twice is prevented
by the applied list in `nlp_state.json`. A user who skips several months applies all pending
deltas in sequence on the next sync.

`nlp_ci_patch.bin` is **replaced** (not merged) when a new full base model ships with a binary
update. The patch starts fresh from the new base. `nlp_learned.bin` is never touched by sync or
by a binary update.

---

## Contribution: Sharing Local Knowledge

When `NLPShareLearned: true` is set in config, the sync operation also uploads a scrubbed copy
of `nlp_learned.bin` to the amass-nlp contributions store. This is **opt-in, default off**.

```
Contribution flow:
  1. Copy nlp_learned.bin → scrubbed_delta
  2. Zero any n-gram with count < NLPShareMinCount (default 5)
     — patterns seen fewer than 5 times likely reflect a single target's naming
  3. Upload scrubbed_delta to owasp-amass/amass-nlp via GitHub API
     (tagged release "contributions" or a dedicated contributions branch)
  4. Record contribution timestamp in nlp_state.json
```

amass-nlp CI aggregates all received contributions before each training run:
- `cmd/aggregate/main.go` merges N contribution files at a fixed scale (0.1 each)
- The aggregated delta is fed into `cmd/train` alongside the standard datasets
- Operator contributions improve the community base model for everyone on the next sync

### Privacy guarantees
- **What is shared**: n-gram counts (statistical patterns over character sequences), not hostnames or FQDNs
- **What is not shared**: the actual subdomains discovered, the target organisation, any raw DNS data
- **Minimum-count threshold**: patterns seen fewer than `NLPShareMinCount` times are zeroed before upload, preventing highly specific single-engagement patterns from being contributed
- **No attribution**: amass-nlp aggregates contributions without any per-operator identifier; the upload contains only the scrubbed model delta
- **Operator responsibility**: the operator is responsible for ensuring their engagement scope and any applicable agreements permit sharing inferred naming-pattern statistics

> n-gram counts at order 4 are statistical abstractions. However, a very dense delta from
> a large engagement could allow a sophisticated observer to infer naming conventions of the
> target organisation. The minimum-count threshold is the primary protection against this.
> Operators enumerating sensitive infrastructure should leave `NLPShareLearned: false`.

---

## Repo 1: `owasp-amass/amass` — Files

### `engine/plugins/nlp/plugin.go`
Main plugin. Implements `et.Plugin`. Registers two handlers:

| Handler | Priority | Purpose |
|---|---|---|
| `NLP-Generator` | 7 | Receives FQDN events; generates candidates; dispatches new FQDNs |
| `NLP-Feedback` | 10 | Receives processed FQDN events; checks for DNS records; updates model |

### `engine/plugins/nlp/model.go`
Three-layer model loader and inference:
- `LoadModel(basePath, ciPatchPath, learnedPath string, ciRate, userRate float64) (*ngramModel, error)`
- `(m) generate(label string, n int, rng *rand.Rand) []string`
- `(m) score(label string) float64`
- `(m) reinforce(label string, positive bool, weight uint32)`
- `(m) save(path string) error`

### `engine/plugins/nlp/feedback.go`
Priority-10 handler. Detects DNS resolution of NLP-generated FQDNs via `support.HasDNSRecordType`
and calls `reinforce` on `nlp_learned.bin`. NXDOMAIN is intentionally neutral.

### `engine/plugins/nlp/persist.go`
Atomic writes for `nlp_learned.bin`. Background flush every 5 minutes. Called from `plugin.Stop()`.

### `engine/plugins/nlp/sync.go` *(new)*
- `SyncModel(cfg *config.Config) error`
- Reads `nlp_state.json`, fetches pending CI delta files from GitHub Releases API
- Merges each into `nlp_ci_patch.bin` at `NLPLearnRateCI`
- Records applied versions; invokes contribution flow if `NLPShareLearned` is true

### `engine/plugins/nlp/contribute.go` *(new)*
- `ContributeLearned(cfg *config.Config) error`
- Copies `nlp_learned.bin`, zeros counts below `NLPShareMinCount`
- Uploads scrubbed delta to amass-nlp via GitHub API
- Records contribution timestamp in `nlp_state.json`

### Modified: `config/config.go`
```go
NLP              bool    // Enable NLP candidate generation (default: true)
NLPCandidates    int     // Max candidates per FQDN (default: 50)
NLPLearnRateUser float64 // Weight of local session feedback (default: 0.5)
NLPLearnRateCI   float64 // Weight of CI community delta (default: 0.05)
NLPModelPath     string  // Override path for base model
NLPCIPatchPath   string  // Override path for CI patch file
NLPLearnPath     string  // Override path for learned weights
NLPStatePath     string  // Override path for state JSON
NLPAutoSync      bool    // Fetch CI deltas on engine startup (default: false)
NLPShareLearned  bool    // Contribute local delta upstream (default: false)
NLPShareMinCount int     // Minimum count before sharing an n-gram (default: 5)
```

### `resources/config.yaml` addition
```yaml
options:
  nlp:
    enabled: true
    candidates: 50
    learn_rate_user: 0.5     # local knowledge weight (dominant)
    learn_rate_ci: 0.05      # community/CI knowledge weight
    auto_sync: false         # fetch CI deltas on engine startup
    share_learned: false     # contribute local delta upstream (opt-in)
    share_min_count: 5       # minimum n-gram count before sharing
```

### `.github/workflows/goreleaser.yml` addition
```yaml
- name: Download latest NLP base model
  run: |
    gh release download --repo owasp-amass/amass-nlp \
      --pattern nlp_model.bin \
      --dir resources/
  env:
    GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

---

## Repo 2: `owasp-amass/amass-nlp`

### `pkg/ngram/ngram.go`
Shared codec (same `NgramModel` struct). Used by all cmd/ tools and by amass (once published).

### `cmd/train/main.go`
Streaming trainer CLI. Reads corpora via `pkg/corpus` (plain text, gzip, SecLists
`COUNT LABEL` format, Tranco `RANK,FQDN` CSV format, FDNS JSON, and zone files).

### `pkg/corpus/corpus.go` *(new)*
Shared corpus reader: gzip auto-detection, streaming scan, and `ExtractHostname` for the
dataset line formats above. Used by both `cmd/train` and `cmd/vocab`.

### `pkg/vocab/{vocab.go,build.go}` *(new)*
Locale vocabulary subsystem. `vocab.go` defines `WeightedToken`/`LocaleVocab`/`Bundle` and
their gob I/O — the field names are kept identical to the amass plugin's
`engine/plugins/nlp/vocab.go` so the bundle round-trips across repos by gob's field-name
matching (verified against the plugin's loader). `build.go` is the differential-frequency
extractor: a hand-curated public-suffix table (no external dependency) splits each host into
subdomain + registered domain, classifies it into a locale group or the gTLD baseline, and a
label's weight becomes the log-odds of its in-locale vs baseline frequency.

### `cmd/vocab/main.go` *(new)*
```
go run ./cmd/vocab --input ct_hostnames.txt --min-count 10 --top 2000 --output nlp_vocab.bin
```
Builds `nlp_vocab.bin` (and optional per-country `nlp_vocab_<cc>.bin` files) from FQDN corpora.
Best fed Certificate Transparency data; bare-label wordlists carry no locale signal.

### `cmd/mkdelta/main.go` *(new)*
```
go run ./cmd/mkdelta --prev prev_model.bin --new nlp_model.bin --output nlp_delta_YYYYMMDD.bin
```
Computes `max(0, new_count - prev_count)` for every n-gram. Produces a sparse delta file
containing only the marginal counts added in this training cycle. Output is a valid `NgramModel`
gob file with the same format as all other model files.

### `cmd/aggregate/main.go` *(new)*
```
go run ./cmd/aggregate --input contrib1.bin --input contrib2.bin --scale 0.1 --output aggregated.bin
```
Merges N contribution delta files into a single aggregated delta at a fixed scale per
contributor. Used by CI before each training run to incorporate operator contributions.

### `.github/workflows/train.yml`
Monthly (1st of month), `workflow_dispatch`, or `repository_dispatch` from amass.

Steps:
1. Download operator contributions from the "contributions" release tag
2. Run `cmd/aggregate` → `aggregated_contribs.bin`
3. Download SecLists `subdomains-top1million-full.7z` (~8.5 MB); hard-fail if < 1,000,000 lines
4. Download Tranco top-1M-with-subdomains CSV; hard-fail if < 500,000 lines
5. Download crt.sh CT log sample (gTLD baseline + bundled locale ccTLDs × 10,000 results)
6. Run `cmd/train --input aggregated_contribs.bin --input seclists-1m.txt --input tranco-1m.txt --input ct_hostnames.txt --output nlp_model.bin`
7. Run `cmd/vocab --input ct_hostnames.txt --input tranco.csv --output nlp_vocab.bin` (omitted if no locale-specific tokens)
8. Run `cmd/mkdelta --prev prev_model.bin --new nlp_model.bin --output nlp_delta_YYYYMMDD.bin`
9. Commit updated `prev_model.bin` to repo
10. Create GitHub Release; upload `nlp_model.bin`, `nlp_delta_YYYYMMDD.bin`, and `nlp_vocab.bin` as assets

> **Note on training data:** Rapid7 Open Data FDNS was the original intended source but
> access is no longer freely available. SecLists and Tranco together provide broader
> coverage from stable, publicly maintained sources. Operator contributions fed back via
> `NLPShareLearned` will further enrich the community model over time.

---

## Files Modified / Created Summary

| Repo | File | Action |
|---|---|---|
| amass | `engine/plugins/nlp/plugin.go` | NEW |
| amass | `engine/plugins/nlp/model.go` | NEW (three-layer loadModel) |
| amass | `engine/plugins/nlp/feedback.go` | NEW |
| amass | `engine/plugins/nlp/persist.go` | NEW |
| amass | `engine/plugins/nlp/sync.go` | NEW |
| amass | `engine/plugins/nlp/contribute.go` | NEW |
| amass | `resources/nlp_model.bin` | NEW (from amass-nlp release) |
| amass | `engine/plugins/load.go` | MODIFY |
| amass | `config/config.go` | MODIFY (expanded NLP fields) |
| amass | `config/brute.go` | MODIFY (loadNLPSettings) |
| amass | `resources/config.yaml` | MODIFY (add nlp: block) |
| amass | `.github/workflows/goreleaser.yml` | MODIFY (model download step) |
| amass-nlp | `pkg/ngram/ngram.go` | NEW |
| amass-nlp | `pkg/corpus/corpus.go` | NEW (shared corpus reader) |
| amass-nlp | `pkg/vocab/{vocab,build}.go` | NEW (locale vocabulary codec + extractor) |
| amass | `engine/plugins/nlp/vocab.go` | NEW (vocab loader/sampler; shared codec) |
| amass | `resources/nlp_vocab.bin` | NEW (from amass-nlp release) |
| amass-nlp | `cmd/train/main.go` | NEW |
| amass-nlp | `cmd/vocab/main.go` | NEW (locale vocabulary builder) |
| amass-nlp | `cmd/mkdelta/main.go` | NEW |
| amass-nlp | `cmd/aggregate/main.go` | NEW |
| amass-nlp | `.github/workflows/train.yml` | NEW |
| amass-nlp | `go.mod` | NEW |

---

## Implementation Phases

### Phase 1 — `amass-nlp` training repo ✓
1. ✓ Create repo with `go.mod`
2. ✓ Define `NgramModel` struct, gob codec in `pkg/ngram/ngram.go`
3. ✓ Implement streaming `cmd/train/main.go`
4. ✓ Train and validate locally (held-out perplexity 10.1 vs. random baseline 38)
5. ✓ Set up `.github/workflows/train.yml` with SecLists + Tranco + crt.sh; hard-fail guards
6. ✓ Write unit tests and perplexity benchmark (`pkg/ngram/ngram_test.go`; 26 tests, 3 benchmarks)
7. Trigger first CI training run; publish initial `nlp_model.bin` release
8. Implement `cmd/mkdelta/main.go`
9. Implement `cmd/aggregate/main.go`
10. Update `train.yml` to produce `nlp_delta_YYYYMMDD.bin` and aggregate contributions

### Phase 2 — amass plugin (generator + three-layer model) ✓ (partial)
1. ✓ Implement `engine/plugins/nlp/model.go` with three-layer `loadModel`
2. ✓ Implement generator handler in `plugin.go` (Priority 7)
3. ✓ Add config fields to `config/config.go` and `config/brute.go`; wire into `load.go`
4. ✓ Unit tests (12 tests; serialisation, generation validity, RFC 1123 filter)
5. Update `loadModel()` signature to accept three sources + two independent rates
6. Add `NLPLearnRateCI`, `NLPCIPatchPath`, `NLPStatePath`, `NLPAutoSync`, `NLPShareLearned`, `NLPShareMinCount` config fields

### Phase 3 — Feedback loop and persistence ✓ (partial)
1. ✓ Implement `feedback.go` handler (Priority 10)
2. ✓ Implement `persist.go`: atomic writes, background flush, `plugin.Stop()` hook
3. Integration tests: mock DNS resolution events → verify delta updates; persist → reload round-trip

### Phase 4 — Sync and contribution
1. Implement `engine/plugins/nlp/sync.go`: fetch CI deltas, update `nlp_ci_patch.bin`, state tracking
2. Implement `engine/plugins/nlp/contribute.go`: scrub, upload, record contribution
3. Wire `--nlp-sync` flag into `oam_enum` and `amass_engine`
4. Unit tests for sync idempotency; contribution scrubbing (verify counts below threshold are zeroed)

### Phase 5 — CI integration and documentation
1. Add model download step to amass `.github/workflows/goreleaser.yml`
2. Update `resources/config.yaml` with `nlp:` block
3. Commit and update `CLAUDE.md` in both repos
4. End-to-end smoke test: `oam_enum` run; confirm NLP-Generator and NLP-Feedback in logs;
   verify `nlp_learned.bin` grows; verify `nlp_ci_patch.bin` updates after `--nlp-sync`

### Phase 6 — Validation and OWASP submission (deferred)
Benchmark NLP candidate hit rate vs. alterations/brute-force on representative targets.
If results are demonstrably superior: submit `amass-nlp` to `owasp-amass/amass-nlp` and
open a PR against the main amass repo targeting the `develop` branch.

---

## Verification

```bash
# Unit tests for the NLP plugin
CGO_ENABLED=0 go test -v ./engine/plugins/nlp/...

# Full integration test
CGO_ENABLED=0 go install -v ./...
oam_enum -d example.com -brute -config ~/.config/amass/config.yaml

# Sync CI delta
amass_engine --nlp-sync

# Confirm three files exist after a run + sync
ls -lh ~/.config/amass/nlp_learned.bin \
        ~/.config/amass/nlp_ci_patch.bin \
        ~/.config/amass/nlp_state.json

# Lint
golangci-lint run ./engine/plugins/nlp/...
```
