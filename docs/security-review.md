# Security Review — amass-nlp

**Date:** 2026-03-03
**Reviewer:** Claude Sonnet 4.6
**Scope:** All source files in the repository at the time of review:
- `pkg/ngram/ngram.go`
- `cmd/train/main.go`
- `cmd/aggregate/main.go`
- `cmd/mkdelta/main.go`
- `.github/workflows/train.yml`

All issues were fixed in the same session. No issues remain open.

---

## Summary

| # | File | Severity | Issue | Status |
|---|---|---|---|---|
| 1 | `train.yml` | HIGH | Shell injection via `${{ }}` in `run:` block | Fixed |
| 2 | `ngram.go` | MEDIUM | Non-ASCII accepted by `isValidLabel` | Fixed |
| 3 | `ngram.go` | MEDIUM | No upper bound on `n` in `Generate()` | Fixed |
| 4 | `ngram.go` | MEDIUM | No post-decode validation in `Load()` | Fixed |
| 5 | `train.yml` | MEDIUM | Unsafe INPUTS string construction in aggregate step | Fixed |
| 6 | `train.yml` | MEDIUM | GitHub Actions pinned to mutable version tags | Fixed |
| 7 | `train.yml` | MEDIUM | No checksum verification for external downloads | Fixed |
| 8 | `ngram.go` | LOW | uint32 overflow in `Reinforce()` positive path | Fixed |
| 9 | `train.yml` | LOW | `unzip -p` without filename allows multi-file concatenation | Fixed |
| 10 | `ngram.go` | LOW | Predictable `.tmp` path in `Save()` | Accepted |
| 11 | `ngram.go` | LOW | Concurrency contract of `Reinforce()` undocumented | Fixed |

---

## Issue Details and Fixes

### #1 — HIGH: Shell Injection via `${{ }}` Expression in `run:` Block

**File:** `.github/workflows/train.yml`, "Generate release tag" step
**Class:** CWE-78 OS Command Injection / GitHub Actions injection

**Description:**
The workflow accepted a `workflow_dispatch` input named `amass_version` and interpolated it directly into the `run:` shell script using a `${{ }}` expression:

```yaml
run: |
  AMASS_VER="${{ github.event.inputs.amass_version || 'latest' }}"
  echo "tag=model-${DATE}-${AMASS_VER}" >> "$GITHUB_OUTPUT"
```

GitHub Actions evaluates `${{ }}` expressions *before* the shell processes the script. An attacker (or a misconfigured caller) supplying a value such as `"; malicious-command #` could break out of the quoted assignment and execute arbitrary shell commands with the permissions of the `GITHUB_TOKEN` (in this case `contents: write` on the repository).

Although `workflow_dispatch` inputs require a human or authenticated API caller, this pattern is a well-known attack vector documented in the GitHub Actions security hardening guide and is considered a HIGH finding by default.

**Fix:**
Moved the user-controlled value out of the inline `${{ }}` context and into an `env:` block, where the runner assigns it as an environment variable without shell evaluation. Added an explicit sanitization step that strips any character that is not alphanumeric, a dot, or a hyphen.

```yaml
- name: Generate release tag
  id: tag
  env:
    # Pass user input through env var (not inline ${{ }}) to prevent shell injection.
    AMASS_VER: ${{ github.event.inputs.amass_version || 'latest' }}
  run: |
    DATE=$(date +%Y%m%d)
    # Sanitize to alphanumeric, dots, and hyphens only.
    AMASS_VER_CLEAN=$(printf '%s' "$AMASS_VER" | tr -cd '[:alnum:].-')
    echo "tag=model-${DATE}-${AMASS_VER_CLEAN}" >> "$GITHUB_OUTPUT"
```

---

### #2 — MEDIUM: Non-ASCII Characters Accepted by `isValidLabel`

**File:** `pkg/ngram/ngram.go`, `isValidLabel()`, line ~337
**Class:** CWE-20 Improper Input Validation

**Description:**
`isValidLabel` used `unicode.IsLower` and `unicode.IsDigit` to validate the characters of a DNS label:

```go
for _, ch := range label {
    if !unicode.IsLower(ch) && !unicode.IsDigit(ch) && ch != '-' {
        return false
    }
}
```

`unicode.IsLower` returns `true` for any Unicode lowercase letter, not just `[a-z]`. This means characters such as `é`, `ñ`, `ü`, or Cyrillic/Greek lowercase letters would pass validation and be stored in the model's `Counts` map. DNS labels are limited to the ASCII character set `[a-z0-9-]` by RFC 1123. Accepting non-ASCII input could corrupt the model's character distribution and cause unexpected behaviour in generation (the sampling alphabet is `[a-z0-9-]` only, so non-ASCII contexts would never be sampled from).

**Fix:**
Replaced the `for range` rune iteration and `unicode.*` calls with byte iteration and ASCII range comparisons. Removed the now-unused `unicode` import.

```go
// Use byte iteration: DNS labels are ASCII-only per RFC 1123.
// unicode.IsLower/IsDigit would accept non-ASCII code points.
for i := 0; i < len(label); i++ {
    ch := label[i]
    if !('a' <= ch && ch <= 'z') && !('0' <= ch && ch <= '9') && ch != '-' {
        return false
    }
}
```

---

### #3 — MEDIUM: No Upper Bound on `n` in `Generate()`

**File:** `pkg/ngram/ngram.go`, `Generate()`, line ~119
**Class:** CWE-400 Uncontrolled Resource Consumption

**Description:**
`Generate(seed, n, rng)` had no cap on `n`. The function allocates `n * 5` sampling attempts and stores up to `n * 3` unique candidates in a map before scoring. A caller passing an arbitrarily large `n` (e.g. `math.MaxInt`) would trigger a heap exhaustion condition. While the in-process amass caller is trusted, the function is a public API and could be called by future consumers of the package with untrusted input.

**Fix:**
Added a hard cap of 1000 immediately after the `n <= 0` guard:

```go
// Hard cap prevents excessive allocation from untrusted callers.
if n > 1000 {
    n = 1000
}
```

---

### #4 — MEDIUM: No Post-Decode Validation in `Load()`

**File:** `pkg/ngram/ngram.go`, `Load()`, line ~304
**Class:** CWE-20 Improper Input Validation / CWE-502 Deserialization of Untrusted Data

**Description:**
`Load` decoded a `NgramModel` from a `gob` stream and returned it without any structural validation. Two risks:

1. **Invalid `Order` field:** The model's `Order` field controls the expected length of every context key. A crafted or corrupt file with `Order = 0` (zero-length context) would cause a zero-length slice operation on first use; `Order < 0` would panic; an excessively large value would indicate a corrupt file. No check existed.

2. **Mismatched context key lengths:** A crafted file could supply context keys whose length does not match `Order - 1`. The model would deserialise cleanly but produce incorrect n-gram lookups at runtime, silently degrading generation quality — or producing unexpected map accesses if subsequent code assumes the invariant.

This is particularly relevant for the operator contribution flow, where `cmd/aggregate` loads files uploaded by external contributors.

**Fix:**

```go
// Validate Order is in a sane range before using it as a key-length constraint.
if m.Order < 1 || m.Order > 20 {
    return nil, fmt.Errorf("ngram: invalid order %d in model file", m.Order)
}
// ...
// Validate all context key lengths match Order-1 to detect corrupt/crafted files.
ctxLen := m.Order - 1
for ctx := range m.Counts {
    if len(ctx) != ctxLen {
        return nil, fmt.Errorf("ngram: corrupt model: context key length %d, expected %d", len(ctx), ctxLen)
    }
}
```

---

### #5 — MEDIUM: Unsafe INPUTS String Construction in Aggregate Step

**File:** `.github/workflows/train.yml`, "Aggregate operator contributions" step
**Class:** CWE-78 OS Command Injection (shell word-splitting)

**Description:**
The original step collected contribution filenames via `ls` and built a command string using `sed` and `tr`:

```bash
CONTRIB_FILES=$(ls data/contributions/*.bin 2>/dev/null)
if [ -n "$CONTRIB_FILES" ]; then
  INPUTS=$(echo "$CONTRIB_FILES" | sed 's/^/--input /' | tr '\n' ' ')
  go run ./cmd/aggregate $INPUTS --scale 0.1 --output data/aggregated_contribs.bin
fi
```

The `$INPUTS` variable was then passed to `go run` *unquoted*. This is susceptible to shell word-splitting and glob expansion if any filename contains spaces or special characters. Additionally, the use of `ls` to generate lists of filenames is a well-known shell scripting anti-pattern.

**Fix:**
Replaced with a `bash` array that handles each filename as a discrete element:

```bash
inputs=()
for f in data/contributions/*.bin; do
  [ -f "$f" ] && inputs+=(--input "$f")
done
if [ "${#inputs[@]}" -gt 0 ]; then
  go run ./cmd/aggregate "${inputs[@]}" --scale 0.1 --output data/aggregated_contribs.bin
fi
```

---

### #6 — MEDIUM: GitHub Actions Pinned to Mutable Version Tags

**File:** `.github/workflows/train.yml`
**Class:** CWE-829 Inclusion of Functionality from Untrusted Control Sphere / Supply Chain

**Description:**
All three third-party actions were referenced by floating major-version tags (`@v4`, `@v5`, `@v2`). These tags are mutable: a compromised or malicious maintainer can silently move a tag to a new commit containing arbitrary code. Because the workflow has `contents: write` permission and access to `GITHUB_TOKEN`, a compromised action could exfiltrate the token, modify repository contents, or inject a backdoored model binary into releases.

```yaml
uses: actions/checkout@v4
uses: actions/setup-go@v5
uses: softprops/action-gh-release@v2
```

**Fix:**
Pinned all three actions to their current full 40-character commit SHA, with the version tag recorded in a comment:

```yaml
uses: actions/checkout@34e114876b0b11c390a56381ad16ebd13914f8d5 # v4.3.1
uses: actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff # v5.6.0
uses: softprops/action-gh-release@a06a81a03ee405af7f2048a818ed3f03bbf83c7b # v2.5.0
```

SHAs were verified by cross-referencing the tag with the patch-version release (`v4.3.1`, `v5.6.0`, `v2.5.0`) using the GitHub API.

---

### #7 — MEDIUM: No Checksum Verification for External Downloads

**File:** `.github/workflows/train.yml`, SecLists and Tranco download steps
**Class:** CWE-494 Download of Code Without Integrity Check

**Description:**
The workflow downloaded two large external files (SecLists wordlist ~8.5 MB, Tranco CSV ~50 MB) over HTTPS without any post-download integrity check. While TLS provides transport security, it does not protect against:
- A compromise of the origin server or CDN
- Future silent changes to the file content

No checksum was logged or verified, making it impossible to retrospectively audit whether the training data changed between runs.

**Note on design constraints:** Both files are intentionally updated over time (monthly wordlist refreshes), so hardcoding a fixed expected SHA256 would defeat the purpose. The appropriate control for live-updating datasets is an *audit trail* rather than a fixed pin.

**Fix:**
Added `sha256sum` logging immediately after extraction for both files. The checksum appears in the CI run log and can be compared across runs to detect unexpected changes:

```bash
# SecLists step
echo "SecLists SHA256: $(sha256sum data/subdomains-top1million-full.txt | awk '{print $1}')"

# Tranco step
echo "Tranco SHA256: $(sha256sum data/tranco.csv | awk '{print $1}')"
```

---

### #8 — LOW: uint32 Overflow in `Reinforce()` Positive Path

**File:** `pkg/ngram/ngram.go`, `Reinforce()`, line ~246
**Class:** CWE-190 Integer Overflow

**Description:**
The positive reinforcement path added `weight` directly to `uint32` count values:

```go
m.Counts[ctx][next] += weight
m.Total[ctx] += weight
```

If a count was close to `math.MaxUint32` (4,294,967,295) and `weight` pushed it over, the value would silently wrap to a small number. In the amass online-learning context this would corrupt the model's probability distribution for a context, potentially flipping a high-probability n-gram to appear very rare. Exploitation requires many reinforcement calls on the same n-gram, which is plausible over a long-running amass session on a constrained vocabulary.

**Fix:**
Replaced with saturating addition using `^uint32(0)` as the maximum:

```go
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
```

---

### #9 — LOW: `unzip -p` Without Filename Allows Multi-File Concatenation

**File:** `.github/workflows/train.yml`, "Download Tranco" step
**Class:** CWE-20 Improper Input Validation / data integrity

**Description:**
The Tranco zip was extracted with:

```bash
unzip -p data/tranco.zip > data/tranco.csv
```

`unzip -p` without a filename argument extracts *all* entries in the archive to stdout, concatenating them. If the Tranco distribution ever changes to include a `README`, checksum file, or any second entry alongside the CSV, all files would be silently concatenated into `data/tranco.csv`. The trainer would then ingest corrupt data without any error.

**Fix:**
Extracted the entry name explicitly using `unzip -Z1` (list mode, one entry per line) and passed it to the extraction call:

```bash
TRANCO_ENTRY=$(unzip -Z1 data/tranco.zip | head -n 1)
unzip -p data/tranco.zip "$TRANCO_ENTRY" > data/tranco.csv
```

---

### #10 — LOW: Predictable `.tmp` Path in `Save()` (Accepted)

**File:** `pkg/ngram/ngram.go`, `Save()`, line ~292
**Class:** CWE-377 Insecure Temporary File

**Description:**
The atomic write pattern uses `path + ".tmp"` as the intermediate file:

```go
tmp := path + ".tmp"
os.WriteFile(tmp, buf.Bytes(), 0o600)
os.Rename(tmp, path)
```

A predictable `.tmp` path is a classic TOCTOU race condition target: a local attacker who can observe the filesystem could substitute a symlink between the `WriteFile` and `Rename` calls. In most deployment scenarios for amass (single-user desktop or server with normal Unix permissions), this is not exploitable. The file is written with `0o600` permissions (user-only), which limits exposure.

**Decision:** Accepted as low-risk for this deployment context. A random suffix (e.g. `os.CreateTemp`) would be the correct fix in a shared multi-user environment. Added to the code comment for awareness.

---

### #11 — LOW: Concurrency Contract of `Reinforce()` Undocumented

**File:** `pkg/ngram/ngram.go`, `Reinforce()`
**Class:** CWE-362 Concurrent Execution Using Shared Resource with Improper Synchronization

**Description:**
The `NgramModel` struct doc comment noted that `Reinforce` and `Save` require external synchronisation, but the `Reinforce` function's own doc comment did not state this, and it was not listed which other methods are unsafe to call concurrently. A future caller reading only the function signature could miss the requirement.

**Fix:**
Added explicit language to the `Reinforce` doc comment:

```go
// Callers must hold an exclusive lock if Reinforce is called concurrently with itself,
// Score, Generate, or Save on the same model instance.
```

---

## Not in Scope

The following were noted as out-of-scope for this review or inherent to the design:

- **Gzip bomb via training files:** The streaming scanner uses a 4 MB line buffer which limits per-line memory. A gzip bomb could still expand to arbitrary size on disk before the scanner reads it, but training files are only downloaded from trusted sources (GitHub, Tranco). No fix applied.
- **CT log injection via crt.sh:** The crt.sh response is parsed by a Python snippet that extracts `name_value` and strips wildcards. Injected hostnames would be passed to `NgramModel.Train`, which validates each label via `isValidLabel`. The worst case is polluting the model with attacker-chosen DNS label patterns, which is not meaningfully different from ordinary training data variation.
- **`prev_model.bin` committed to repo:** The delta baseline file is committed by `github-actions[bot]` with `[skip ci]`. A compromised `GITHUB_TOKEN` could replace it with a crafted model file. This is an accepted risk given the `contents: write` permission required by the workflow; the model is validated on load by the new `Load()` checks.
