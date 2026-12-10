package timeline

import (
	"regexp"
	"strings"
)

// signatureSeparator cannot appear in a statement, so joined steps never run into each other.
const signatureSeparator = "\x1f"

var (
	stringLiteralPattern = regexp.MustCompile(`(?s)(?:\b[eE])?'(?:[^']|'')*'`)
	uuidPattern          = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	parameterPattern     = regexp.MustCompile(`\$\d+`)
	numberPattern        = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
	valueListPattern     = regexp.MustCompile(`\?(?:\s*,\s*\?)+`)
	rowListPattern       = regexp.MustCompile(`\(\?\)(?:\s*,\s*\(\?\))+`)
)

// Signature names what a moment did without the values in it, so that the same step can be found again in another run,
// even when the ids, timestamps and batch sizes are different there.
func (m Moment) Signature() string {
	parts := make([]string, 0, len(m.Steps)+2)
	parts = append(parts, string(m.Kind), m.Process)

	for _, step := range m.Steps {
		parts = append(parts, shapeOf(step))
	}

	return strings.Join(parts, signatureSeparator)
}

// shapeOf replaces every literal in a statement or path with a question mark and folds lists of them into one.
func shapeOf(step string) string {
	shape := stringLiteralPattern.ReplaceAllString(step, "?")
	shape = uuidPattern.ReplaceAllString(shape, "?")
	shape = parameterPattern.ReplaceAllString(shape, "?")
	shape = numberPattern.ReplaceAllString(shape, "?")
	shape = valueListPattern.ReplaceAllString(shape, "?")
	shape = rowListPattern.ReplaceAllString(shape, "(?)")

	return strings.ToLower(strings.Join(strings.Fields(shape), " "))
}
