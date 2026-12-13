package proof

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

func writeReceipt(test string, bound Bound, result Result, ok bool) error {
	path := os.Getenv("ASSURE_PROOF_RECEIPT")
	if path == "" {
		return nil
	}
	hash, err := boundDigest(bound)
	if err != nil {
		return err
	}
	line, err := json.Marshal(struct {
		Package     string            `json:"package"`
		Test        string            `json:"test"`
		Name        string            `json:"name"`
		BoundSHA256 string            `json:"bound_sha256"`
		States      uint64            `json:"states"`
		Transitions uint64            `json:"transitions"`
		Assumed     uint64            `json:"assumed"`
		PerAction   map[string]uint64 `json:"per_action"`
		OK          bool              `json:"ok"`
	}{os.Getenv("ASSURE_PROOF_PACKAGE"), test, bound.Name, hash, result.States, result.Transitions, result.Assumed, result.PerAction, ok})
	if err != nil {
		return fmt.Errorf("encode proof receipt: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("open proof receipt: %w", err)
	}
	// Write a single line in one append so test processes can share the file.
	_, writeErr := f.Write(append(line, '\n'))
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("append proof receipt: %w", err)
	}
	return nil
}

// The ledger uses the same JSON array protocol. encoding/json sorts map keys.
func boundDigest(bound Bound) (string, error) {
	data, err := json.Marshal([]any{bound.Name, bound.Claim, bound.Depth, bound.Domain,
		bound.WantCases, bound.WantAssumed, bound.WantPerAction})
	if err != nil {
		return "", fmt.Errorf("encode proof bound: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}
