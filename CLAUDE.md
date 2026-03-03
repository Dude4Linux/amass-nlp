# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

`amass-nlp` is the training companion for the OWASP Amass NLP plugin. It is a standalone Go module that:

1. Defines the `NgramModel` struct and gob codec in `pkg/ngram/` — the canonical serialisation format shared between all tools in this repo and the amass plugin.
2. Provides a streaming trainer CLI in `cmd/train/` that builds a character-level 4-gram language model from large hostname datasets (SecLists, Tranco, crt.sh CT logs).
3. Provides a delta tool in `cmd/mkdelta/` that computes the marginal counts between two model versions, enabling incremental community updates.
4. Provides an aggregation tool in `cmd/aggregate/` that merges operator contribution deltas before training, incorporating real-world naming patterns from consenting operators.
5. Publishes `nlp_model.bin` (full model) and `nlp_delta_YYYYMMDD.bin` (monthly increment) as GitHub Release assets consumed by the amass sync and release pipelines.

The module name is `github.com/owasp-amass/amass-nlp`. It is **not yet published** to `owasp-amass`; it lives locally at `~/DevOps/amass-nlp` during development.

The amass plugin lives in the companion repo at `~/DevOps/amass` on branch `feature/nlp-plugin`. The plugin embeds its own copy of the model logic (not importing this module) to avoid a dependency cycle during the pre-publication phase; only the binary files are shared.

## Commands

```bash
# Build all tools
go build ./...

# Run all tests
go test -v ./...

# Run tests with coverage
go test -v -coverprofile=coverage.out ./...

# Format code (required before commit)
go fmt ./...

# Lint (required before commit)
golangci-lint run ./...

# Train a model from local wordlists (quick smoke test)
go run ./cmd/train \
  --input ~/DevOps/amass/resources/namelist.txt \
  --input ~/DevOps/amass/resources/alterations.txt \
  --order 4 \
  --output nlp_model.bin

# Train from production datasets
go run ./cmd/train \
  --input seclists-1m.txt \
  --input tranco-1m.txt \
  --input ct_hostnames.txt \
  --order 4 \
  --output nlp_model.bin

# Compute a delta between two model versions
go run ./cmd/mkdelta \
  --prev prev_model.bin \
  --new nlp_model.bin \
  --output nlp_delta_20260301.bin

# Aggregate operator contributions
go run ./cmd/aggregate \
  --input contrib1.bin \
  --input contrib2.bin \
  --scale 0.1 \
  --output aggregated_contribs.bin
```

No `CGO_ENABLED=0` required — this module is pure Go and has no C dependencies.

## Architecture

```
amass-nlp/
├── pkg/ngram/ngram.go         # NgramModel: Train, Generate, Score, Reinforce, Merge, Save/Load
├── cmd/train/main.go          # Streaming trainer CLI
├── cmd/mkdelta/main.go        # Compute new_model − prev_model (marginal counts)
├── cmd/aggregate/main.go      # Merge N operator contribution deltas
├── .github/workflows/
│   └── train.yml              # Monthly CI: aggregate contribs → train → mkdelta → GH Release
├── prev_model.bin             # Previous release model (committed; updated in CI for delta baseline)
└── go.mod                     # module github.com/owasp-amass/amass-nlp
```

### `pkg/ngram/ngram.go`

The core model. Key types and functions:

| Symbol | Purpose |
|---|---|
| `NgramModel` | Sparse map: `context → next_char → count`; gob-serialisable |
| `New(order int)` | Create empty model (typically `order=4`) |
| `(m) Train(label string)` | Ingest one DNS label; updates counts |
| `(m) Generate(seed, n, rng)` | Sample n candidates via Markov chain; returns RFC-1123-valid labels ranked by score |
| `(m) Score(label string)` | Mean log-prob per character (Laplace-smoothed); higher = more likely |
| `(m) Reinforce(label, positive, weight)` | Online learning: increment or decrement counts |
| `(m) Merge(other, scale)` | Blend another model's counts into this one at the given scale |
| `(m) Save(path string)` | Atomic gob write (`.tmp` + rename) |
| `Load(r io.Reader)` | Deserialise from any reader |
| `LoadFile(path string)` | Convenience wrapper |

Model file format: `encoding/gob`-serialised `NgramModel` struct. The `Version` field allows forward-compatibility checks. All four model files used by amass (`nlp_model.bin`, `nlp_ci_patch.bin`, `nlp_learned.bin`, contribution deltas) use this identical format.

Character vocabulary: `[a-z0-9-]` (37 symbols) + end token. Context window: `Order-1` characters (3 for a 4-gram). Sparse map storage is typically 2–3 MB for real-world training data.

### `cmd/train/main.go`

Streaming trainer. Reads hostname files line by line (O(1) memory per line). Supports:
- **Plain text**: one hostname per line
- **Gzip-compressed**: detected via content sniffing (first 512 bytes)
- **SecLists format**: `COUNT LABEL` per line — strips the leading count field
- **Tranco CSV**: `RANK,FQDN` — strips the rank column, extracts labels from full FQDNs
- **FDNS JSON**: `{"name":"host.example.com",...}` — extracts `name` field
- **Zone file format**: `host.example.com. 300 IN A 1.2.3.4` — extracts first field

Every label from every hostname is extracted and fed to `NgramModel.Train`.

### `cmd/mkdelta/main.go` *(to be implemented)*

Computes the marginal n-gram counts between two model versions:
```
delta[ctx][ch] = max(0, new_count[ctx][ch] - prev_count[ctx][ch])
```
Output is a valid `NgramModel` gob file containing only the new counts added in this training
cycle. Used by CI after each training run to produce `nlp_delta_YYYYMMDD.bin`. `prev_model.bin`
is committed to the repo and updated in CI after each release.

### `cmd/aggregate/main.go` *(to be implemented)*

Merges N operator contribution delta files into a single aggregated delta:
```
aggregated[ctx][ch] += scale × contrib_i[ctx][ch]   for each contributor i
```
Used by CI before each training run to incorporate operator contributions into the community model.
A fixed scale per contributor (default 0.1) prevents any single operator from dominating the result.

### `.github/workflows/train.yml`

Triggered monthly (1st of month), manually (`workflow_dispatch`), or by `repository_dispatch`
from the amass release pipeline.

Steps:
1. Download operator contributions from the "contributions" release tag
2. Run `cmd/aggregate` → `aggregated_contribs.bin`
3. Download SecLists `subdomains-top1million-full.7z` (~8.5 MB); hard-fail if < 1,000,000 lines
4. Download Tranco top-1M-with-subdomains CSV; hard-fail if < 500,000 lines
5. Download crt.sh CT log sample (6 TLDs × 10,000 results)
6. Run `cmd/train` on all inputs → `nlp_model.bin`
7. Run `cmd/mkdelta --prev prev_model.bin --new nlp_model.bin` → `nlp_delta_YYYYMMDD.bin`
8. Commit updated `prev_model.bin`
9. Create GitHub Release; upload both `nlp_model.bin` and `nlp_delta_YYYYMMDD.bin`

## Three-Layer Model (amass side)

At startup the amass plugin composes an effective model from three independent sources:

```
effective = base_model                           (shipped with binary, never changed at runtime)
          + NLPLearnRateCI   × nlp_ci_patch.bin  (community delta, replaced on --nlp-sync)
          + NLPLearnRateUser × nlp_learned.bin   (local knowledge, dominant, never replaced)
```

This repo is responsible for producing `nlp_model.bin` (base) and `nlp_delta_YYYYMMDD.bin`
(CI patch). The amass plugin downloads deltas and writes them into `nlp_ci_patch.bin`.

**Why the separation matters:** local naming conventions must outweigh generic internet-wide
patterns. Keeping them in separate files lets amass apply `NLPLearnRateUser > NLPLearnRateCI`
reliably — co-mingling them into one file would destroy this guarantee permanently.

## Operator Contribution Flow

When an amass operator sets `NLPShareLearned: true`, the amass `--nlp-sync` operation also
uploads a scrubbed copy of their `nlp_learned.bin` to the "contributions" release tag in this
repo. CI aggregates all contributions before the next training run.

**Privacy safeguards:**
- Only n-gram counts are uploaded — no raw hostnames or FQDNs
- Counts below `NLPShareMinCount` (default 5) are zeroed before upload
- No operator identifier is attached to the contribution
- Opt-in only; `NLPShareLearned` defaults to `false`

This creates a feedback loop: operators who enumerate real infrastructure contribute naming
patterns; the community model improves; better candidates benefit all operators on next sync.

## Relationship to the amass Plugin

The amass plugin (`~/DevOps/amass`, branch `feature/nlp-plugin`) contains:
- `engine/plugins/nlp/model.go` — private copy of the model logic (unexported types)
- `engine/plugins/nlp/sync.go` — fetches CI deltas, updates `nlp_ci_patch.bin`
- `engine/plugins/nlp/contribute.go` — scrubs and uploads `nlp_learned.bin`
- `resources/nlp_model.bin` — bootstrap model (40 KB, trained from `namelist.txt` + `alterations.txt`)

The binary format is identical between this repo and the plugin. The plugin can load any
`NgramModel` gob file produced by any tool in this repo.

When amass-nlp is published to `owasp-amass/amass-nlp`, the private copy in `model.go` will
be replaced with an import of `github.com/owasp-amass/amass-nlp/pkg/ngram`.

## Remaining Work

### High priority
1. **`cmd/mkdelta/main.go`** — not yet implemented; needed before CI can produce delta files
2. **`cmd/aggregate/main.go`** — not yet implemented; needed to incorporate contributions
3. **First CI training run** — trigger workflow, publish initial `nlp_model.bin` release
4. **Update `train.yml`** — add aggregate and mkdelta steps; add contributions download

### Medium priority
5. **Model quality gate in CI** — perplexity check on held-out set before publishing release
6. **amass goreleaser step** — `goreleaser.yml` model download not yet written
7. **Contributions release tag** — create "contributions" tag in repo for operator uploads to land

### Low priority
8. **crt.sh sampling is shallow** — max 60k hostnames; consider larger query
9. **README** — none exists

## Development Notes

- This repo is pure Go; no CGO, no external C libraries.
- The `encoding/gob` format is not self-describing. If the `NgramModel` struct fields change, increment `Version` and add a migration path in `Load`.
- Large training files must be processed streaming — never load into memory.
- All writes to model files must be atomic: write `.tmp`, then `os.Rename`.
- Delta files use the same `NgramModel` format as full models; a delta is simply a model with sparse counts representing only the marginal increment.
- `prev_model.bin` is committed to the repo and must be updated in CI after each release so future delta computations have the correct baseline.
