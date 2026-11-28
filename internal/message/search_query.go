package message

import (
	"strconv"
	"strings"
	"time"
)

// searchQuery is a user search string split into free text (matched with
// FTS5) and operator conditions (applied as SQL on the messages row).
//
// Supported operators (case-insensitive, values may be "quoted"):
//
//	from:alice            sender name or address contains "alice"
//	to:bob                To or Cc contains "bob"
//	subject:invoice       subject contains "invoice"
//	has:attachment        has an attachment (also has:attachments)
//	is:unread / is:read   read state
//	is:starred            starred (also is:flagged)
//	after:2024-01-31      on or after the date (also YYYY/MM/DD)
//	before:2024-02-01     before the date
//	newer_than:7d         within the last N days/weeks/months/years (d/w/m/y)
//	older_than:1y         older than N days/weeks/months/years
//
// Anything else — including a word with an unknown "prefix:" — is free text.
type searchQuery struct {
	text      string   // free text, already prepared for FTS5 MATCH ("" = none)
	highlight string   // terms to highlight in results
	clauses   []string // SQL conditions on alias "m.", ANDed together
	args      []any    // arguments for clauses, in order
}

// parseSearchQuery splits query into FTS text and operator conditions. now
// anchors newer_than/older_than.
func parseSearchQuery(query string, now time.Time) searchQuery {
	var sq searchQuery
	var freeWords, highlightWords []string

	for _, tok := range tokenizeSearch(query) {
		key, val, isOp := splitOperator(tok)
		if isOp && sq.addOperator(key, val, now) {
			if key == "from" || key == "to" || key == "subject" {
				highlightWords = append(highlightWords, val)
			}
			continue
		}
		freeWords = append(freeWords, tok)
		highlightWords = append(highlightWords, tok)
	}

	sq.text = prepareFTSQuery(strings.Join(freeWords, " "))
	sq.highlight = strings.Join(highlightWords, " ")
	return sq
}

// tokenizeSearch splits on whitespace, keeping "quoted values" (including
// key:"quoted value") together and dropping the quotes.
func tokenizeSearch(query string) []string {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range query {
		switch {
		case r == '"':
			inQuote = !inQuote
		case !inQuote && (r == ' ' || r == '\t' || r == '\n'):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return tokens
}

// splitOperator splits "key:value" into lowercase key and value.
func splitOperator(tok string) (key, val string, ok bool) {
	i := strings.IndexByte(tok, ':')
	if i <= 0 || i == len(tok)-1 {
		return "", "", false
	}
	return strings.ToLower(tok[:i]), tok[i+1:], true
}

// addOperator appends the SQL for one operator. It returns false for an
// unknown operator or an invalid value, so the token is searched as text.
func (sq *searchQuery) addOperator(key, val string, now time.Time) bool {
	switch key {
	case "from":
		like := likePattern(val)
		sq.add("(m.from_email LIKE ? ESCAPE '\\' OR m.from_name LIKE ? ESCAPE '\\')", like, like)
	case "to":
		like := likePattern(val)
		sq.add("(m.to_list LIKE ? ESCAPE '\\' OR m.cc_list LIKE ? ESCAPE '\\')", like, like)
	case "subject":
		sq.add("m.subject LIKE ? ESCAPE '\\'", likePattern(val))
	case "has":
		switch strings.ToLower(val) {
		case "attachment", "attachments":
			sq.add("m.has_attachments = 1")
		default:
			return false
		}
	case "is":
		switch strings.ToLower(val) {
		case "unread":
			sq.add("m.is_read = 0")
		case "read":
			sq.add("m.is_read = 1")
		case "starred", "flagged":
			sq.add("m.is_starred = 1")
		default:
			return false
		}
	case "after", "before":
		day, ok := parseSearchDate(val)
		if !ok {
			return false
		}
		// m.date is stored as UTC text starting "YYYY-MM-DD", so a date
		// prefix compares correctly as a string.
		if key == "after" {
			sq.add("m.date >= ?", day.Format("2006-01-02"))
		} else {
			sq.add("m.date < ?", day.Format("2006-01-02"))
		}
	case "newer_than", "older_than":
		cutoff, ok := relativeCutoff(val, now)
		if !ok {
			return false
		}
		ts := cutoff.UTC().Format("2006-01-02 15:04:05")
		if key == "newer_than" {
			sq.add("m.date >= ?", ts)
		} else {
			sq.add("m.date < ?", ts)
		}
	default:
		return false
	}
	return true
}

func (sq *searchQuery) add(clause string, args ...any) {
	sq.clauses = append(sq.clauses, clause)
	sq.args = append(sq.args, args...)
}

// empty reports whether the query has nothing to search for.
func (sq searchQuery) empty() bool {
	return sq.text == "" && len(sq.clauses) == 0
}

// ftsJoin is the FTS join, needed only when there is free text.
func (sq searchQuery) ftsJoin() string {
	if sq.text == "" {
		return ""
	}
	return " JOIN messages_fts fts ON m.rowid = fts.rowid "
}

// where returns the conditions (to follow "WHERE <scope> AND ") and their
// arguments.
func (sq searchQuery) where() (string, []any) {
	parts := make([]string, 0, len(sq.clauses)+1)
	args := make([]any, 0, len(sq.args)+1)
	if sq.text != "" {
		parts = append(parts, "messages_fts MATCH ?")
		args = append(args, sq.text)
	}
	parts = append(parts, sq.clauses...)
	args = append(args, sq.args...)
	if len(parts) == 0 {
		return "1 = 1", args
	}
	return strings.Join(parts, " AND "), args
}

// likePattern builds a LIKE "contains" pattern, escaping % and _.
func likePattern(val string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(val) + "%"
}

func parseSearchDate(val string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", "2006/01/02"} {
		if t, err := time.Parse(layout, val); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// relativeCutoff parses "7d", "2w", "3m", "1y" into now minus that span.
func relativeCutoff(val string, now time.Time) (time.Time, bool) {
	if len(val) < 2 {
		return time.Time{}, false
	}
	n, err := strconv.Atoi(val[:len(val)-1])
	if err != nil || n < 0 {
		return time.Time{}, false
	}
	switch strings.ToLower(val[len(val)-1:]) {
	case "d":
		return now.AddDate(0, 0, -n), true
	case "w":
		return now.AddDate(0, 0, -7*n), true
	case "m":
		return now.AddDate(0, -n, 0), true
	case "y":
		return now.AddDate(-n, 0, 0), true
	}
	return time.Time{}, false
}
