package scanner

import (
	"encoding/json"
	"testing"
)

func TestContiguousChapterRangeSequentialNumbering(t *testing.T) {
	rules := CompileVolumeParseRules("")
	names := []string{
		"1인 방송의 전설이 되다 001-025",
		"1인 방송의 전설이 되다 026-050",
		"1인 방송의 전설이 되다 051-075",
		"1인 방송의 전설이 되다 076-100",
		"1인 방송의 전설이 되다 176-194",
	}

	lastVolNum := -1
	for idx, name := range names {
		parsedNum, parsedUnit, sequential, ok := parseVolumeNumberWithRules(name, false, rules)
		if !ok || !sequential {
			t.Fatalf("expected sequential match for %q, got num=%d unit=%s seq=%v ok=%v", name, parsedNum, parsedUnit, sequential, ok)
		}
		if parsedUnit != "volume" {
			t.Fatalf("expected unit=volume for %q, got %q", name, parsedUnit)
		}
		var assignNum int
		if lastVolNum < 0 {
			assignNum = 1
		} else {
			assignNum = lastVolNum + 1
		}
		lastVolNum = assignNum
		if assignNum != idx+1 {
			t.Fatalf("expected volume_number=%d for %q, got %d", idx+1, name, assignNum)
		}
	}
}

func TestExplicitMarkersTakePriorityOverRangeRule(t *testing.T) {
	rules := CompileVolumeParseRules("")

	num, unit, seq, ok := parseVolumeNumberWithRules("작품명 3권 (051-075)", false, rules)
	if !ok || seq || num != 3 || unit != "volume" {
		t.Fatalf("expected explicit 3권 to win, got num=%d unit=%s seq=%v ok=%v", num, unit, seq, ok)
	}

	num, unit, seq, ok = parseVolumeNumberWithRules("작품명 v02 026-050", false, rules)
	if !ok || seq || num != 2 || unit != "volume" {
		t.Fatalf("expected explicit v02 to win, got num=%d unit=%s seq=%v ok=%v", num, unit, seq, ok)
	}
}

func TestCustomRegexRuleExtractedAndSequential(t *testing.T) {
	custom := []VolumeParseRule{
		{
			ID:        "custom-book",
			Name:      "Book prefix",
			Pattern:   `(?i)Book\s*(?P<volume>\d+)`,
			Unit:      "volume",
			Numbering: "extracted",
			Enabled:   true,
		},
		{
			ID:        "custom-part-range",
			Name:      "Part range",
			Pattern:   `(?i)Part\s*(?P<start>\d+)~(?P<end>\d+)`,
			Unit:      "volume",
			Numbering: "sequential",
			Enabled:   true,
		},
	}
	raw, _ := json.Marshal(custom)
	rules := CompileVolumeParseRules(string(raw))

	num, unit, seq, ok := parseVolumeNumberWithRules("My Novel Book 12", false, rules)
	if !ok || seq || num != 12 || unit != "volume" {
		t.Fatalf("expected custom extracted Book 12, got num=%d unit=%s seq=%v ok=%v", num, unit, seq, ok)
	}

	_, unit, seq, ok = parseVolumeNumberWithRules("My Novel Part 1~10", false, rules)
	if !ok || !seq || unit != "volume" {
		t.Fatalf("expected custom sequential Part 1~10, got unit=%s seq=%v ok=%v", unit, seq, ok)
	}
}

func TestValidateVolumeParseRulesJSON(t *testing.T) {
	if _, err := ValidateVolumeParseRulesJSON("not-json"); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if _, err := ValidateVolumeParseRulesJSON(`[{"id":"x","name":"bad","pattern":"[invalid","unit":"volume","numbering":"extracted","enabled":true}]`); err == nil {
		t.Fatal("expected error for invalid regex")
	}
	if _, err := ValidateVolumeParseRulesJSON(`[{"id":"x","name":"bad","pattern":"(\\d+)","unit":"invalid","numbering":"extracted","enabled":true}]`); err == nil {
		t.Fatal("expected error for invalid unit")
	}
	if rules, err := ValidateVolumeParseRulesJSON(DefaultVolumeParseRulesJSON()); err != nil || len(rules) == 0 {
		t.Fatalf("expected default rules JSON to validate, got len=%d err=%v", len(rules), err)
	}
}
