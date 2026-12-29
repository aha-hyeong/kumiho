package scanner

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	VolumeParseRulesSettingKey  = "volume_parse_rules"
	BuiltinChapterRangeRuleID   = "builtin-chapter-range-bundle"
	maxCustomVolumeParseRules   = 50
)

// VolumeParseRule defines a configurable regex rule for extracting volume/chapter
// numbering metadata from filenames during library scans.
type VolumeParseRule struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Pattern   string `json:"pattern"`
	Unit      string `json:"unit"`      // "volume" | "chapter"
	Numbering string `json:"numbering"` // "extracted" | "sequential"
	Enabled   bool   `json:"enabled"`
}

// CompiledVolumeParseRule holds a validated, precompiled VolumeParseRule.
type CompiledVolumeParseRule struct {
	Rule VolumeParseRule
	Re   *regexp.Regexp
}

// DefaultVolumeParseRules returns the built-in metadata parsing rules.
func DefaultVolumeParseRules() []VolumeParseRule {
	return []VolumeParseRule{
		{
			ID:        BuiltinChapterRangeRuleID,
			Name:      "회차 묶음 범위 (예: 001-025 → 순차 권수)",
			Pattern:   `(?i)(?:^|[\s._\-\[(])(?P<start>\d+)\s*[-~]\s*(?P<end>\d+)(?:$|[\s._\-\])])`,
			Unit:      "volume",
			Numbering: "sequential",
			Enabled:   true,
		},
	}
}

// DefaultVolumeParseRulesJSON returns the JSON-encoded built-in rules.
func DefaultVolumeParseRulesJSON() string {
	raw, err := json.Marshal(DefaultVolumeParseRules())
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// ValidateVolumeParseRulesJSON validates a JSON-encoded slice of VolumeParseRule.
func ValidateVolumeParseRulesJSON(raw string) ([]VolumeParseRule, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultVolumeParseRules(), nil
	}

	var rules []VolumeParseRule
	if err := json.Unmarshal([]byte(trimmed), &rules); err != nil {
		return nil, fmt.Errorf("invalid volume_parse_rules JSON: %w", err)
	}
	if len(rules) > maxCustomVolumeParseRules {
		return nil, fmt.Errorf("volume_parse_rules cannot exceed %d entries", maxCustomVolumeParseRules)
	}

	for i, rule := range rules {
		if strings.TrimSpace(rule.Pattern) == "" {
			return nil, fmt.Errorf("rule[%d]: pattern must not be empty", i)
		}
		if _, err := regexp.Compile(rule.Pattern); err != nil {
			return nil, fmt.Errorf("rule[%d] (%s): invalid regex: %w", i, rule.Name, err)
		}
		if rule.Unit != "volume" && rule.Unit != "chapter" {
			return nil, fmt.Errorf("rule[%d]: unit must be 'volume' or 'chapter'", i)
		}
		if rule.Numbering != "extracted" && rule.Numbering != "sequential" {
			return nil, fmt.Errorf("rule[%d]: numbering must be 'extracted' or 'sequential'", i)
		}
	}

	return rules, nil
}

// CompileVolumeParseRules parses and compiles configured rules, falling back to defaults.
func CompileVolumeParseRules(raw string) []CompiledVolumeParseRule {
	rules, err := ValidateVolumeParseRulesJSON(raw)
	if err != nil {
		rules = DefaultVolumeParseRules()
	}

	compiled := make([]CompiledVolumeParseRule, 0, len(rules))
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		re, compErr := regexp.Compile(rule.Pattern)
		if compErr != nil {
			continue
		}
		compiled = append(compiled, CompiledVolumeParseRule{
			Rule: rule,
			Re:   re,
		})
	}
	return compiled
}

func matchCompiledRule(name string, cr CompiledVolumeParseRule) (num int, unit string, sequential bool, matched bool) {
	m := cr.Re.FindStringSubmatch(name)
	if len(m) == 0 {
		return 0, "", false, false
	}

	subexpNames := cr.Re.SubexpNames()
	named := make(map[string]string, len(subexpNames))
	for i, expName := range subexpNames {
		if i > 0 && i < len(m) && expName != "" {
			named[expName] = m[i]
		}
	}

	// If both start and end groups exist (range rule), require end > start
	// so strings like dates or descending tokens don't false-match as ascending bundles.
	if startStr, hasStart := named["start"]; hasStart {
		if endStr, hasEnd := named["end"]; hasEnd {
			startVal, err1 := strconv.Atoi(startStr)
			endVal, err2 := strconv.Atoi(endStr)
			if err1 != nil || err2 != nil || endVal <= startVal {
				return 0, "", false, false
			}
		}
	}

	unit = cr.Rule.Unit
	if unit == "" {
		unit = "volume"
	}

	if cr.Rule.Numbering == "sequential" {
		return 0, unit, true, true
	}

	// Extracted numbering: check (?P<volume>...), (?P<chapter>...), (?P<number>...), (?P<start>...), or first capture group.
	for _, key := range []string{"volume", "chapter", "number", "start"} {
		if val, ok := named[key]; ok && val != "" {
			if n, err := strconv.Atoi(val); err == nil {
				return n, unit, false, true
			}
		}
	}
	for i := 1; i < len(m); i++ {
		if n, err := strconv.Atoi(m[i]); err == nil {
			return n, unit, false, true
		}
	}

	return 0, "", false, false
}

// parseExplicitVolumeNumber checks only explicit volume/chapter markers
// (Prologue, v01/vol01, c001/ch001, Korean 권/화/회/부) without bare-number fallback.
func parseExplicitVolumeNumber(name string) (int, string, bool) {
	if rePrologue.MatchString(name) {
		for _, match := range reVolKorean.FindAllStringSubmatch(name, -1) {
			if match[2] == "화" || match[2] == "회" {
				if n, err := strconv.Atoi(match[1]); err == nil {
					return n, "chapter", true
				}
			}
		}
		return 0, "volume", true
	}

	if m := reVolPrefix.FindStringSubmatch(name); len(m) > 1 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n, "volume", true
		}
	}

	if mCh := reVolChapter.FindStringSubmatch(name); len(mCh) > 1 {
		if n, err := strconv.Atoi(mCh[1]); err == nil {
			return n, "chapter", true
		}
	}

	if mKor := reVolKorean.FindStringSubmatch(name); len(mKor) > 2 {
		if n, err := strconv.Atoi(mKor[1]); err == nil {
			unit := "volume"
			if mKor[2] == "회" || mKor[2] == "화" {
				unit = "chapter"
			}
			return n, unit, true
		}
	}

	return 0, "", false
}

// parseVolumeNumberWithRules evaluates custom rules, explicit markers, built-in range rules,
// and finally the legacy bare-number fallback in priority order.
func parseVolumeNumberWithRules(name string, isDir bool, rules []CompiledVolumeParseRule) (int, string, bool, bool) {
	// 1. User-defined custom rules take highest priority.
	for _, cr := range rules {
		if strings.HasPrefix(cr.Rule.ID, "builtin-") {
			continue
		}
		if num, unit, seq, ok := matchCompiledRule(name, cr); ok {
			return num, unit, seq, true
		}
	}

	// 2. Explicit built-in markers (v01, 1권, 1화, c001, 프롤로그).
	if num, unit, ok := parseExplicitVolumeNumber(name); ok {
		return num, unit, false, true
	}

	// 3. Built-in configurable rules (e.g. chapter-range bundles like 001-025, 026-050 → sequential volume).
	for _, cr := range rules {
		if !strings.HasPrefix(cr.Rule.ID, "builtin-") {
			continue
		}
		if num, unit, seq, ok := matchCompiledRule(name, cr); ok {
			return num, unit, seq, true
		}
	}

	// 4. Fallback to legacy parseVolumeNumber (bare numbers, etc.).
	if num, unit, ok := parseVolumeNumber(name); ok {
		return num, unit, false, true
	}

	if isDir {
		return 0, "volume", false, false
	}
	return 0, "volume", false, false
}
