package relay

import (
	"fmt"
	"regexp"
	"strings"
)

// maxReasons is how many lines of reasons a refusal shows.
const maxReasons = 20

// reason is why a ref, or the whole repository, is refused.
type reason struct{ subject, text string }

// Refusal is what a client is told of a fetch or push that is refused for one
// reason, on one line whatever why holds. subject is the repository or the ref, ""
// when neither is known.
func Refusal(operation, subject, why string) string {
	return refusalText(operation, subject, []reason{{subject, why}})
}

// refusalText is what a client is told of a fetch or push of repo that is
// refused: a line for each reason.
func refusalText(operation, repo string, reasons []reason) string {
	var lines []string
	for _, r := range reasons[:min(len(reasons), maxReasons)] {
		lines = append(lines, refusalLine(operation, r))
	}
	if left := len(reasons) - maxReasons; left > 0 {
		lines = append(lines, refusalLine(operation, reason{repo, fmt.Sprintf("%d more reasons were left out", left)}))
	}
	return strings.Join(lines, "\n")
}

func refusalLine(operation string, r reason) string {
	line := operation + " refused: "
	if r.subject != "" {
		line += r.subject + ": "
	}
	return shown(line + r.text)
}

// movedRefusal is the one refusal that bd sync retries on: a pull and another
// push can win.
func movedRefusal(repo string) string {
	return shown("push refused: "+repo+": ") + "the upstream changed (non-fast-forward); fetch, merge and push again"
}

var controlCharacters = regexp.MustCompile(`\p{Cc}`)

// shown is one line of a refusal. What it quotes can neither start a line of its
// own, which could pass for another message, nor make bd sync retry.
func shown(line string) string {
	return WithoutRetryPhrases(controlCharacters.ReplaceAllString(line, " "))
}

// subjectOf is a ref as refusals name it: a branch by its name.
func subjectOf(ref string) string { return strings.TrimPrefix(ref, branchPrefix) }

// pushRacePattern is the pattern of bd 1.4.0 (cmd/bd/sync.go) by which bd sync
// takes a refusal for a race that a pull and another push would win.
var pushRacePattern = regexp.MustCompile(
	`(?i)behind|fast.?forward|not\s+(an\s+)?ancestor|stale\s+info|fetch\s+first|contains\s+work\s+that\s+you\s+do\s+not\s+have`)

// WithoutRetryPhrases splits each phrase bd would retry on, leaving it readable.
func WithoutRetryPhrases(text string) string {
	for pushRacePattern.MatchString(text) {
		text = pushRacePattern.ReplaceAllStringFunc(text, hyphenated)
	}
	return text
}

// hyphenated puts a hyphen after the first letter of phrase.
func hyphenated(phrase string) string {
	letters := []rune(phrase)
	return string(letters[0]) + "-" + string(letters[1:])
}
