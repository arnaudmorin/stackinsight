package gerrit

import (
	"regexp"
	"strconv"
	"strings"
)

// Vote is a label vote found in a review message.
type Vote struct {
	Label string
	Value int
}

var (
	// "Patch Set 3: Code-Review+2 Workflow+1"
	patchSetLine = regexp.MustCompile(`^Patch Set (\d+):(.*)$`)
	voteToken    = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*?)([+-]\d+)$`)
	coAuthor     = regexp.MustCompile(`(?mi)^\s*Co-Authored-By:\s*(.*?)\s*<([^<>\s]+@[^<>\s]+)>\s*$`)
	ciReport     = regexp.MustCompile(`(?i)^(build (succeeded|failed|successful|failure|aborted)|.*\b(ci|zuul)\b.*\b(success|failure|passed|failed)\b)`)
)

// ParseVotes returns the votes cast in a review message, in order, with the
// patch set number they apply to (0 when the message is not a vote message).
// Vote removals ("-Code-Review") are ignored.
func ParseVotes(message string) (patchSet int, votes []Vote) {
	first, _, _ := strings.Cut(message, "\n")
	m := patchSetLine.FindStringSubmatch(strings.TrimSpace(first))
	if m == nil {
		return 0, nil
	}
	patchSet, _ = strconv.Atoi(m[1])
	for _, tok := range strings.Fields(m[2]) {
		v := voteToken.FindStringSubmatch(tok)
		if v == nil {
			continue
		}
		value, err := strconv.Atoi(v[2])
		if err != nil {
			continue
		}
		votes = append(votes, Vote{Label: v[1], Value: value})
	}
	return patchSet, votes
}

// MessageBody returns a review message without its "Patch Set N: ..." line.
func MessageBody(message string) string {
	first, rest, found := strings.Cut(message, "\n")
	if patchSetLine.MatchString(strings.TrimSpace(first)) {
		if !found {
			return ""
		}
		return strings.TrimSpace(rest)
	}
	return strings.TrimSpace(message)
}

// IsCIReport reports whether a review message looks like a CI system
// reporting a build result.
func IsCIReport(message string) bool {
	body := MessageBody(message)
	first, _, _ := strings.Cut(body, "\n")
	return ciReport.MatchString(strings.TrimSpace(first))
}

// CoAuthor is a Co-Authored-By trailer of a commit message.
type CoAuthor struct {
	Name  string
	Email string
}

// ParseCoAuthors returns the Co-Authored-By trailers of a commit message,
// without duplicates (by lower-cased email).
func ParseCoAuthors(message string) []CoAuthor {
	var out []CoAuthor
	seen := map[string]bool{}
	for _, m := range coAuthor.FindAllStringSubmatch(message, -1) {
		email := strings.ToLower(strings.TrimSpace(m[2]))
		if seen[email] {
			continue
		}
		seen[email] = true
		out = append(out, CoAuthor{Name: strings.TrimSpace(m[1]), Email: email})
	}
	return out
}
