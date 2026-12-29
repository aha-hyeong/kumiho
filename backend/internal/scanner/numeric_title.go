package scanner

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func isTitleBoundaryRune(r rune) bool {
	return unicode.IsSpace(r) || r == '_' || r == '-' || r == '.' || r == '[' || r == '(' || r == '~' || r == ':' || r == '/'
}

func stripSingleSeriesPrefixForParsing(prefixRaw, nameRaw string) (string, bool) {
	prefix := strings.TrimSpace(norm.NFC.String(prefixRaw))
	name := strings.TrimSpace(norm.NFC.String(nameRaw))
	if prefix == "" || name == "" {
		return nameRaw, false
	}

	// 파일명 전체가 시리즈명/폴더명과 동일하면(예: "1984.epub", "86.zip"),
	// 제목 속 숫자를 권 번호로 오인하지 않도록 빈 문자열을 반환한다.
	if strings.EqualFold(name, prefix) {
		return "", true
	}

	prefixRunes := []rune(prefix)
	nameRunes := []rune(name)
	if len(nameRunes) <= len(prefixRunes) {
		return nameRaw, false
	}
	if !strings.EqualFold(string(nameRunes[:len(prefixRunes)]), prefix) {
		return nameRaw, false
	}
	if !isTitleBoundaryRune(nameRunes[len(prefixRunes)]) {
		return nameRaw, false
	}

	rest := strings.TrimLeftFunc(string(nameRunes[len(prefixRunes):]), func(r rune) bool {
		return unicode.IsSpace(r) || r == '_' || r == '-' || r == '.' || r == ':' || r == '/'
	})
	return strings.TrimSpace(rest), true
}

// stripSeriesTitleForParsing removes the leading series title or folder name before
// volume/chapter number extraction so numeric series titles (e.g. "1984", "86",
// "20세기 소년") are never misparsed as volume numbers.
func stripSeriesTitleForParsing(seriesTitle, folderName, displayName string) string {
	if seriesTitle != "" {
		if stripped, matched := stripSingleSeriesPrefixForParsing(seriesTitle, displayName); matched {
			return stripped
		}
	}
	if folderName != "" && !strings.EqualFold(folderName, seriesTitle) {
		if stripped, matched := stripSingleSeriesPrefixForParsing(folderName, displayName); matched {
			return stripped
		}
	}
	return displayName
}
