package services

import (
	"regexp"
	"strings"
)

const (
	instructionsStart = "<system_instructions>\n"
	instructionsEnd   = "\n</system_instructions>\n\n"
)

var instructionsMarker = regexp.MustCompile(`(?i)<(\s*/?\s*system_instructions)`)

// WithInstructions puts Nairi's text in front of a message, between markers, for a tool that takes both as one
// text. Without them the agent reads Nairi's rules as the person's words, and saves them to its memory.
func WithInstructions(instructions, message string) string {
	if instructions == "" {
		return message
	}
	if marked, ok := strings.CutPrefix(message, instructionsStart); ok {
		return instructionsStart + instructions + "\n\n" + marked // one block: the turn's rules are in front already
	}
	return instructionsStart + instructions + instructionsEnd + message
}

// WithoutInstructionMarkers changes markers in text from people, so nobody can pass their words off as Nairi's.
func WithoutInstructionMarkers(message string) string {
	return instructionsMarker.ReplaceAllString(message, "&lt;$1")
}
