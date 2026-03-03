# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

`amass-nlp` is the training companion for the OWASP Amass NLP plugin. It is a standalone Go module that:

1. Defines the `NgramModel` struct and gob codec in `pkg/ngram/` — the canonical serialisation format shared between the trainer and the amass plugin.
2. Provides a streaming trainer CLI in `cmd/train/` that builds a character-level 4-gram language model from large hostname datasets (Rapid7 FDNS, crt.sh CT logs, plain wordlists).
3. Publishes the trained `nlp_model.bin` as a GitHub Release asset, which the amass release pipeline downloads before packaging binaries.

The module name is `github.com/owasp-amass/amass-nlp`. It is **not yet published** to `owasp-amass`; it lives locally at `~/DevOps/amass-nlp` during development.

The amass plugin lives in the companion repo at `~/DevOps/amass` on branch `feature/nlp-plugin`. The plugin embeds its own copy of the model logic (not importing this module) to avoid a dependency cycle during the pre-publication phase; only the binary `nlp_model.bin` is shared.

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

# Train from a larger dataset (gzip or plain text)
go run ./cmd/train \
  --input rapid7_fdns_a.json.gz \
  --input ct_hostnames.txt \
  --order 4 \
  --output nlp_model.bin
```

No `CGO_ENABLED=0` required — this module is pure Go and has no C dependencies.

## Architecture

```
amass-nlp/
├── pkg/ngram/ngram.go       # NgramModel: Train, Generate, Score, Reinforce, Merge, Save/Load
├── cmd/train/main.go        # Streaming trainer CLI (handles gzip, FDNS JSON, zone files)
├── .github/workflows/
│   └── train.yml            # Weekly CI: Rapid7 FDNS + crt.sh → nlp_model.bin → GH Release
└── go.mod                   # module github.com/owasp-amass/amass-nlp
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
| `(m) Reinforce(label, positive, weight)` | Online learning: increment (positive) or decrement (negative) counts |
| `(m) Merge(other, scale)` | Blend a learned delta into the base model at startup |
| `(m) Save(path string)` | Atomic gob write (`.tmp` + rename) |
| `Load(r io.Reader)` | Deserialise from any reader |
| `LoadFile(path string)` | Convenience wrapper |

Model file format: `encoding/gob`-serialised `NgramModel` struct. The `Version` field allows forward-compatibility checks.

Character vocabulary: `[a-z0-9-]` (37 symbols) + end token. Context window: `Order-1` characters (3 for a 4-gram). Dense storage would be 37³ × 37 × 4 bytes ≈ 7.5 MB; sparse map storage is typically < 1 MB for real-world training data.

### `cmd/train/main.go`

Streaming trainer. Reads hostname files line by line (O(1) memory per line — handles 100M+ line Rapid7 datasets). Supports:
- **Plain text**: one hostname per line
- **Gzip-compressed**: detected via content sniffing (first 512 bytes)
- **Rapid7 FDNS JSON**: `{"name":"host.example.com","type":"A","value":"..."}` — extracts `name` field
- **Zone file format**: `host.example.com. 300 IN A 1.2.3.4` — extracts first field, strips trailing dot

Every label from every hostname is extracted and fed to `NgramModel.Train`.

### `.github/workflows/train.yml`

Triggered weekly (Monday 02:00 UTC), manually (`workflow_dispatch`), or by `repository_dispatch` from the amass release pipeline.

Steps:
1. Download latest Rapid7 FDNS A-record dataset (~10 GB compressed)
2. Sample crt.sh CT logs via public API (6 TLDs × 10,000 results)
3. Run `cmd/train` on all available inputs
4. Publish `nlp_model.bin` as a versioned GitHub Release

## Model Design

**Why 4-grams:** Context of 3 characters captures patterns like `api-v{N}`, `-prod`, `us-east`, `k8s-` without needing a transformer or GPU. Inference is microseconds per candidate.

**Generation:** Seed the generator with the trailing `Order-1` characters of a known label, then sample next characters from the Laplace-smoothed distribution until the end token or `MaxLabelLen` (63) is reached. Generate 5× candidates, score all, return top N.

**Online learning:**
- **Positive**: resolved FQDN → increment n-gram counts (weight 1 per event)
- **Negative**: structurally invalid label → decrement counts (suppresses bad patterns)
- **NXDOMAIN**: neutral — a valid name that happens to be inactive today may become live; the model must not converge on only currently-known names

**Persistence:** The amass plugin writes a learned delta to `~/.config/amass/nlp_learned.bin`. At next startup it merges: `effective_count = base_count + learnRate * learned_count` (default `learnRate = 0.1`).

## Relationship to the amass Plugin

The amass plugin (`~/DevOps/amass`, branch `feature/nlp-plugin`) contains:
- `engine/plugins/nlp/model.go` — private copy of the model logic (unexported types, same algorithm)
- `resources/nlp_model.bin` — bootstrap model (40 KB) trained from `namelist.txt` + `alterations.txt`

The binary format (`encoding/gob` of `NgramModel`) is identical between this repo and the plugin. The plugin can load any `nlp_model.bin` produced by `cmd/train`.

When amass-nlp is published to `owasp-amass/amass-nlp`, the plan is to replace the private copy in `engine/plugins/nlp/model.go` with an import of `github.com/owasp-amass/amass-nlp/pkg/ngram`.

## Known Gaps / Remaining Work

1. **No tests** — `pkg/ngram/` has no `*_test.go`. Needed:
   - Unit tests for `Train`, `Score`, `Generate`, `Reinforce`, `Merge`, `Save`/`Load` (analogous to those in `engine/plugins/nlp/nlp_test.go` in the amass repo)
   - A perplexity benchmark against a held-out hostname test set

2. **No `go.sum`** — `go mod tidy` must be run and the result committed before the module builds cleanly from a fresh clone.

3. **Fragile Rapid7 URL discovery** — the workflow scrapes the HTML page with a `grep` regex; if the page structure changes, training silently falls back to the crt.sh sample only. Should be replaced with a stable URL pattern or the Rapid7 Open Data API.

4. **No model quality gate in CI** — the workflow publishes whatever `cmd/train` produces. A perplexity check on a held-out set (or a minimum candidate-diversity check) should gate the release.

5. **crt.sh sampling is shallow** — 6 TLDs × 10,000 results = at most 60,000 hostnames. Ideally use a full CT log dump or a larger crt.sh query.

6. **amass goreleaser step not written** — the amass `.github/workflows/goreleaser.yml` should download the latest `nlp_model.bin` from this repo's releases before packaging. That step has not been added yet.

7. **README** — none exists.

## Development Notes

- This repo is pure Go; no CGO, no external C libraries.
- The `encoding/gob` format is not self-describing. If the `NgramModel` struct fields change, increment `Version` and add a migration path in `Load`.
- Large training files (Rapid7 FDNS) must be processed streaming; never load into memory.
- All writes to `nlp_model.bin` should be atomic (write `.tmp`, rename) to prevent corruption.
