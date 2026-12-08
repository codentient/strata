// Package publish owns the plan's publication contract: the approval-ready
// artifact that `strata plan` writes and the publication record that makes
// the artifact eligible for apply. It is deliberately free of file I/O —
// the CLI (or any future writer) composes the file operations around the
// pure data and hashing helpers here.
package publish

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	// ArtifactFileName is the plan artifact, written at the project root.
	ArtifactFileName = "strata.plan.json"
	// HistoryFileName is the append-only JSONL history file. It is never
	// rewritten or repaired by the CLI.
	HistoryFileName = "strata.history.json"
	// TempFileName is the intermediate name of the artifact. A ".new"
	// suffix keeps it out of the way of the real artifact and lets the
	// next run find and clean a stale temp left by an interrupted write.
	TempFileName = "strata.plan.json.new"

	// Version is the artifact schema version.
	Version = 1

	// ClassificationNonDestructive and ClassificationDestructive are the
	// binary per-delta and plan-level risk classifications.
	ClassificationNonDestructive = "non-destructive"
	ClassificationDestructive    = "destructive"
)

// Step is one rendered plan step: the per-delta classification the artifact
// carries alongside the payload.
type Step struct {
	Object      string `json:"object"`
	Kind        string `json:"kind"`
	Phase       string `json:"phase"`
	Destructive bool   `json:"destructive"`
	Reason      string `json:"reason"`
}

// Classification returns the binary classification of one step.
func (s Step) Classification() string {
	if s.Destructive {
		return ClassificationDestructive
	}
	return ClassificationNonDestructive
}

// Artifact is the approval-ready plan: the ordered payload the reviewer
// approves, the hashes that lock it to the desired-state file and the live
// snapshot, the per-delta and plan-level classifications, the change
// summary, and the fresh nonce the publication record carries.
type Artifact struct {
	Version            int    `json:"version"`
	Engine             string `json:"engine"`
	Target             string `json:"target"`
	DesiredStateSHA256 string `json:"desired_state_sha256"`
	SnapshotSHA256     string `json:"snapshot_sha256"`
	Payload            string `json:"payload"`
	PayloadSHA256      string `json:"payload_sha256"`
	PlanClassification string `json:"plan_classification"`
	Steps              []Step `json:"steps"`
	Summary            string `json:"summary"`
	PublishedNonce     string `json:"published_nonce"`
}

// Classification returns the plan-level binary classification the artifact
// carries. An empty plan is explicitly non-destructive.
func (a *Artifact) Classification() string {
	if a == nil || a.PlanClassification == "" {
		return ClassificationNonDestructive
	}
	return a.PlanClassification
}

// Build constructs an immutable artifact from the rendered plan's facts.
// The payload hash is recomputed from the payload bytes so the artifact is
// self-consistent by construction; the caller supplies the snapshot hash
// computed from the snapshot the delta was rendered from.
func Build(engineName, target, desiredStateSHA256, snapshotSHA256, payload, planClassification string, steps []Step, summary, nonce string) *Artifact {
	return &Artifact{
		Version:            Version,
		Engine:             engineName,
		Target:             target,
		DesiredStateSHA256: desiredStateSHA256,
		SnapshotSHA256:     snapshotSHA256,
		Payload:            payload,
		PayloadSHA256:      PayloadSHA256(payload),
		PlanClassification: planClassification,
		Steps:              steps,
		Summary:            summary,
		PublishedNonce:     nonce,
	}
}

// Marshal serializes the artifact to JSON.
func (a *Artifact) Marshal() ([]byte, error) {
	if a == nil {
		return nil, fmt.Errorf("publish: nil artifact")
	}
	b, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("publish: marshal artifact: %w", err)
	}
	return b, nil
}

// HashBytes is the sha256 of the bytes, hex-encoded. It is the hash the
// artifact carries for the desired-state file, the payload, and the
// publication record.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// PayloadSHA256 hashes the payload string.
func PayloadSHA256(payload string) string {
	return HashBytes([]byte(payload))
}

// FreshNonce returns a fresh random nonce for one publication, hex-encoded
// (16 bytes, 32 hex characters). A fresh nonce per publication guarantees
// the consumed-artifact gate cannot be bypassed by republishing content; a
// failed read is a named error, never a panic.
func FreshNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("publish: crypto/rand unavailable: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ComposeSummary builds the human-readable change summary: one line per
// step, formed from the step's reason — which already names the objects,
// the derived history tables, and the preserved settings. An empty plan
// has an empty summary.
func ComposeSummary(steps []Step) string {
	if len(steps) == 0 {
		return ""
	}
	lines := make([]string, 0, len(steps))
	for _, s := range steps {
		lines = append(lines, "- "+s.Reason)
	}
	return strings.Join(lines, "\n")
}

// --- history -----------------------------------------------------------------

// Outcome is the apply/publish state a history record carries. The CLI
// appends one record per plan publication or per apply invocation; it never
// rewrites or repairs the history file.
type Outcome string

const (
	OutcomePublished   Outcome = "published"
	OutcomeSuccess     Outcome = "success"
	OutcomeFailure     Outcome = "failure"
	OutcomeInterrupted Outcome = "interrupted"
	OutcomeRefused     Outcome = "refused"
)

func (o Outcome) known() bool {
	switch o {
	case OutcomePublished, OutcomeSuccess, OutcomeFailure, OutcomeInterrupted, OutcomeRefused:
		return true
	}
	return false
}

// HistoryRecord is one append-mode line of strata.history.json. Artifact
// hash, nonce, and target are nullable: a record written before the
// connection (or the artifact) was available carries nulls, e.g. a refusal
// recorded before the database was opened.
type HistoryRecord struct {
	ArtifactHash   *string  `json:"artifact_hash"`
	PublishedNonce *string  `json:"published_nonce"`
	Target         *string  `json:"target"`
	Outcome        Outcome  `json:"outcome"`
	Objects        []string `json:"objects"`
	LastBatch      *string  `json:"last_attempted_batch"`
	CommitState    *string  `json:"commit_state"`
	Timestamp      string   `json:"timestamp"`
}

// PublicationRecord builds the record appended after a successful artifact
// rename. The artifact hash is the sha256 of the artifact bytes — the gate
// compares exactly that value, recomputed from the artifact's contents,
// never the nonce alone.
func PublicationRecord(a *Artifact, artifactBytes []byte, ts time.Time) *HistoryRecord {
	hash := HashBytes(artifactBytes)
	nonce := a.PublishedNonce
	target := a.Target
	return &HistoryRecord{
		ArtifactHash:   &hash,
		PublishedNonce: &nonce,
		Target:         &target,
		Outcome:        OutcomePublished,
		Objects:        []string{},
		LastBatch:      nil,
		CommitState:    nil,
		Timestamp:      ts.UTC().Format(time.RFC3339Nano),
	}
}

// ApplyRecord builds the terminal record appended after an apply
// invocation. artifactHash, nonce, and target are nullable: a refusal
// before the artifact was read or before the connection could be opened
// carries nulls, e.g. a preflight refusal. objects is the record's account
// of what was applied — the confirmed batches, in recorded order, in
// consumption of the payload. lastBatch and commitState name the last
// attempted batch; a zero-batch record carries nil lastBatch with
// commitState "none".
func ApplyRecord(artifactHash, nonce, target *string, outcome Outcome, objects []string, lastBatch *string, commitState string, ts time.Time) *HistoryRecord {
	if objects == nil {
		objects = []string{}
	}
	return &HistoryRecord{
		ArtifactHash:   artifactHash,
		PublishedNonce: nonce,
		Target:         target,
		Outcome:        outcome,
		Objects:        objects,
		LastBatch:      lastBatch,
		CommitState:    &commitState,
		Timestamp:      ts.UTC().Format(time.RFC3339Nano),
	}
}

// ValidateHistoryBytes checks every line of the history file: a line that
// does not parse, carries an unknown outcome, or carries an unparseable
// timestamp means the file is damaged and the CLI must not add to it. A
// missing file is valid (nothing recorded yet); a file whose lines are
// all blank is valid too.
func ValidateHistoryBytes(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	lines := strings.Split(string(b), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue // tolerate a trailing newline
		}
		record := &HistoryRecord{}
		if err := json.Unmarshal([]byte(line), record); err != nil {
			return fmt.Errorf("publish: history line %d: %w", i+1, err)
		}
		if !record.Outcome.known() {
			return fmt.Errorf("publish: history line %d: unknown outcome %q", i+1, record.Outcome)
		}
		if _, err := time.Parse(time.RFC3339Nano, record.Timestamp); err != nil {
			return fmt.Errorf("publish: history line %d: unparseable timestamp %q", i+1, record.Timestamp)
		}
	}
	return nil
}

// ParseHistoryRecords parses the lines of a history file into records.
// ValidateHistoryBytes must pass first; a line that does not parse is
// returned as an error rather than skipped.
func ParseHistoryRecords(b []byte) ([]*HistoryRecord, error) {
	records := []*HistoryRecord{}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		record := &HistoryRecord{}
		if err := json.Unmarshal([]byte(line), record); err != nil {
			return nil, fmt.Errorf("publish: history line %d: %w", i+1, err)
		}
		records = append(records, record)
	}
	return records, nil
}
