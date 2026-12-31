package domain

import "testing"

func TestReviewMetaIncomplete(t *testing.T) {
	for _, c := range []struct {
		succeeded, total int
		want             bool
	}{
		{1, 1, false}, // the configuration asks for one reviewer
		{1, 2, true},
		{2, 2, false},
		{1, 3, true},
		{2, 3, false},
		{2, 4, false}, // half of them, not more
		{2, 5, true},
		{3, 5, false},
		{0, 0, false}, // a review from a version that did not count them
	} {
		if got := (ReviewMeta{ReviewersSucceeded: c.succeeded, ReviewersTotal: c.total}).Incomplete(); got != c.want {
			t.Errorf("%d of %d reviewers: incomplete = %v, want %v", c.succeeded, c.total, got, c.want)
		}
	}
}
