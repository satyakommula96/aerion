package sync

import (
	"errors"
	"fmt"
	"testing"

	"github.com/hkdb/aerion/internal/message"
)

func TestBodyUpdateCounts(t *testing.T) {
	cases := []struct {
		name               string
		err                error
		fetched            int
		wantSaved, wantBad int
	}{
		{"success", nil, 10, 10, 0},
		{"whole batch failed", errors.New("commit failed"), 10, 0, 10},
		{"partial", &message.PartialBatchError{Failed: 1, Total: 10, Err: errors.New("busy")}, 10, 9, 1},
		{"wrapped partial", fmt.Errorf("ctx: %w", &message.PartialBatchError{Failed: 3, Total: 5, Err: errors.New("busy")}), 5, 2, 3},
		{"failed capped at fetched", &message.PartialBatchError{Failed: 7, Total: 7, Err: errors.New("busy")}, 4, 0, 4},
	}
	for _, c := range cases {
		saved, bad := bodyUpdateCounts(c.err, c.fetched)
		if saved != c.wantSaved || bad != c.wantBad {
			t.Errorf("%s: got saved=%d failed=%d, want %d/%d", c.name, saved, bad, c.wantSaved, c.wantBad)
		}
	}
}
