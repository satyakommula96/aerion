package message

import (
	"sort"
	"testing"
	"time"
)

func TestParseSearchQuery(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		query       string
		wantText    bool
		wantClauses int
	}{
		{"invoice", true, 0},
		{"from:alice", false, 1},
		{`from:"Alice Smith" budget`, true, 1},
		{"has:attachment is:unread", false, 2},
		{"after:2024-01-01 before:2024/02/01", false, 2},
		{"newer_than:7d", false, 1},
		{"has:pizza", true, 0},     // unknown value: searched as text
		{"before:yesterday", true, 0}, // invalid date: searched as text
		{"http://example.com", true, 0},
		{"", false, 0},
	}
	for _, c := range cases {
		sq := parseSearchQuery(c.query, now)
		if (sq.text != "") != c.wantText || len(sq.clauses) != c.wantClauses {
			t.Errorf("%q: text=%q clauses=%v", c.query, sq.text, sq.clauses)
		}
	}
}

func TestLikePatternEscapes(t *testing.T) {
	if got := likePattern(`50%_off\`); got != `%50\%\_off\\%` {
		t.Fatalf("likePattern = %q", got)
	}
}

// End to end against a migrated database: operators filter correctly alone
// and combined with free text.
func TestSearchConversationsWithOperators(t *testing.T) {
	s, accountID, folderID := newBodyFailedTestStore(t)

	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 9, 0, 0, 0, time.UTC) }
	msgs := []*Message{
		{UID: 1, MessageID: "<1@x>", Subject: "Q1 budget", FromName: "Alice Smith", FromEmail: "alice@corp.com", ToList: `[{"address":"me@x.com"}]`, Date: day(2024, 1, 10), IsRead: false, HasAttachments: true, BodyText: "numbers attached"},
		{UID: 2, MessageID: "<2@x>", Subject: "Lunch", FromName: "Bob", FromEmail: "bob@corp.com", ToList: `[{"address":"me@x.com"}]`, Date: day(2024, 2, 20), IsRead: true, BodyText: "pizza at noon"},
		{UID: 3, MessageID: "<3@x>", Subject: "Budget review", FromName: "Bob", FromEmail: "bob@corp.com", ToList: `[{"address":"team@x.com"}]`, Date: day(2024, 3, 5), IsRead: true, IsStarred: true, BodyText: "see the budget"},
		{UID: 4, MessageID: "<4@x>", Subject: "50% off sale", FromName: "Shop", FromEmail: "deals@shop.com", ToList: `[{"address":"me@x.com"}]`, Date: day(2024, 3, 6), IsRead: false, BodyText: "deals"},
	}
	for _, m := range msgs {
		m.AccountID, m.FolderID = accountID, folderID
		m.ThreadID = m.MessageID
		if err := s.Create(m); err != nil {
			t.Fatalf("create %d: %v", m.UID, err)
		}
	}

	subjects := func(query string) []string {
		t.Helper()
		res, total, err := s.SearchConversations(folderID, query, 0, 50, "")
		if err != nil {
			t.Fatalf("%q: %v", query, err)
		}
		var got []string
		for _, r := range res {
			got = append(got, r.Subject)
		}
		sort.Strings(got)
		if total != len(got) {
			t.Fatalf("%q: total=%d but %d results", query, total, len(got))
		}
		return got
	}
	expect := func(query string, want ...string) {
		t.Helper()
		got := subjects(query)
		sort.Strings(want)
		if len(got) != len(want) {
			t.Errorf("%q = %v, want %v", query, got, want)
			return
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q = %v, want %v", query, got, want)
				return
			}
		}
	}

	expect("budget", "Q1 budget", "Budget review")
	expect("from:alice", "Q1 budget")
	expect(`from:"Alice Smith"`, "Q1 budget")
	expect("from:bob budget", "Budget review")
	expect("to:team", "Budget review")
	expect("subject:lunch", "Lunch")
	expect("has:attachment", "Q1 budget")
	expect("is:unread", "Q1 budget", "50% off sale")
	expect("is:starred", "Budget review")
	expect("after:2024-03-01", "Budget review", "50% off sale")
	expect("before:2024-02-01", "Q1 budget")
	expect("after:2024-02-01 before:2024-03-06", "Lunch", "Budget review")
	expect("subject:50%", "50% off sale") // % is literal, not a wildcard
	expect("from:nobody")
}
