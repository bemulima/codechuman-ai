package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/resilience"
)

// Save counters and identity digests in the existing bounded checkpoint.
// The maximum reference is 32 + 4*2 + 1 + 128 + 64 + 7 separators = 240 bytes.
type progress struct {
	stage                        string
	model, read, accept, lookups int
	retry                        bool
	intent, replyDigest          string
}

func policyID(p resilience.Policy) string {
	raw, _ := json.Marshal(p)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:16])
}

func (s progress) encode(p resilience.Policy) checkpoint.State {
	retry := 0
	if s.retry {
		retry = 1
	}
	return checkpoint.State{Step: "ft1." + s.stage, Ref: fmt.Sprintf("%s:%d:%d:%d:%d:%d:%s:%s",
		policyID(p), s.model, s.read, s.accept, s.lookups, retry, s.intent, s.replyDigest)}
}

func loadProgress(state checkpoint.State, p resilience.Policy) (progress, error) {
	// An existing pending v1 call has no proof it is safe to retry. Allow
	// only a positive receipt. Existing read checkpoints keep their intent.
	switch state.Step {
	case "":
		if state == (checkpoint.State{}) {
			return progress{stage: "generate"}, nil
		}
	case "selecting":
		if state.Ref == "" {
			return progress{stage: "selecting", model: 1}, nil
		}
	case "read":
		if flow.ValidIntent(state.Ref) {
			return progress{stage: "read", model: 1, intent: state.Ref}, nil
		}
	case "accepting":
		if flow.ValidIntent(state.Ref) {
			return progress{stage: "accepting", model: 1, read: 1, accept: 1, intent: state.Ref}, nil
		}
	}
	parts := strings.Split(state.Ref, ":")
	if len(parts) != 8 || parts[0] != policyID(p) {
		return progress{}, checkpoint.ErrConflict
	}
	s := progress{stage: strings.TrimPrefix(state.Step, "ft1."), retry: parts[5] == "1", intent: parts[6], replyDigest: parts[7]}
	for i, n := range []*int{&s.model, &s.read, &s.accept, &s.lookups} {
		v, err := strconv.Atoi(parts[i+1])
		if err != nil || v < 0 || v > p.MaxAttempts {
			return progress{}, checkpoint.ErrConflict
		}
		*n = v
	}
	if s.encode(p) != state || s.model == 0 {
		return progress{}, checkpoint.ErrConflict
	}
	if s.replyDigest != "" {
		b, err := hex.DecodeString(s.replyDigest)
		if err != nil || len(b) != sha256.Size {
			return progress{}, checkpoint.ErrConflict
		}
	}
	valid := false
	switch s.stage {
	case "selecting":
		valid = s.intent == "" && s.read == 0 && s.accept == 0 && s.replyDigest == ""
	case "read":
		valid = flow.ValidIntent(s.intent) && s.lookups == 0 && !s.retry && s.accept <= s.read && (s.accept > 0) == (s.replyDigest != "")
	case "accepting":
		valid = flow.ValidIntent(s.intent) && s.accept > 0 && s.read >= s.accept && (s.replyDigest != "" || !s.retry)
	}
	if !valid {
		return progress{}, checkpoint.ErrConflict
	}
	return s, nil
}

func replyDigest(reply flow.Reply) string {
	// Hash the actual bytes of both strings, including non-UTF-8 data.
	body := sha256.Sum256([]byte(reply.Body))
	reason := sha256.Sum256([]byte(reply.Reason))
	sum := sha256.Sum256(append(body[:], reason[:]...))
	return hex.EncodeToString(sum[:])
}
