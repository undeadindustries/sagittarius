package slash

import "strings"

const atSkillPrefix = "@skill:"

// scanLeadingSkillToken peels one leading "@skill:<name>" token from s,
// honoring backslash-escaped spaces and double-quoted names (matching
// internal/atmention token scanning).
func scanLeadingSkillToken(s string) (token, rest string, ok bool) {
	s = strings.TrimLeft(s, " \t\r\n")
	if len(s) <= len(atSkillPrefix) || !strings.EqualFold(s[:len(atSkillPrefix)], atSkillPrefix) {
		return "", s, false
	}
	i := len(atSkillPrefix)
	if s[i] == '"' {
		i++
		for i < len(s) && s[i] != '"' {
			i++
		}
		if i < len(s) {
			i++
		}
		if i <= len(atSkillPrefix)+2 {
			return "", s, false
		}
		return s[:i], strings.TrimLeft(s[i:], " \t\r\n"), true
	}
	for i < len(s) {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			break
		}
		i++
	}
	if i == len(atSkillPrefix) {
		return "", s, false
	}
	return s[:i], strings.TrimLeft(s[i:], " \t\r\n"), true
}

// extractLeadingSkillMentions peels all consecutive leading "@skill:<name>"
// tokens from s and returns them alongside the trimmed remainder.
func extractLeadingSkillMentions(s string) (skills []string, rest string) {
	rest = strings.TrimSpace(s)
	for {
		tok, tail, ok := scanLeadingSkillToken(rest)
		if !ok {
			return skills, strings.TrimSpace(rest)
		}
		skills = append(skills, tok)
		rest = tail
	}
}
