package scanner

import "testing"

func TestStripSeriesTitleForParsingNumericTitles(t *testing.T) {
	tests := []struct {
		name        string
		seriesTitle string
		folderName  string
		displayName string
		wantNum     int
		wantOK      bool
	}{
		{
			name:        "pure numeric title single file should not parse title as volume number",
			seriesTitle: "1984",
			folderName:  "1984",
			displayName: "1984",
			wantNum:     0,
			wantOK:      false,
		},
		{
			name:        "pure numeric title with suffix text only",
			seriesTitle: "1984",
			folderName:  "1984",
			displayName: "1984 (완결)",
			wantNum:     0,
			wantOK:      false,
		},
		{
			name:        "pure numeric title with volume number after prefix",
			seriesTitle: "86",
			folderName:  "86",
			displayName: "86 02",
			wantNum:     2,
			wantOK:      true,
		},
		{
			name:        "title containing number single file",
			seriesTitle: "20세기 소년",
			folderName:  "20세기 소년",
			displayName: "20세기 소년",
			wantNum:     0,
			wantOK:      false,
		},
		{
			name:        "bare numeric filename without series title prefix still parses",
			seriesTitle: "나 혼자만 레벨업",
			folderName:  "나 혼자만 레벨업",
			displayName: "03",
			wantNum:     3,
			wantOK:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := stripSeriesTitleForParsing(tc.seriesTitle, tc.folderName, tc.displayName)
			if target == "" {
				if tc.wantOK {
					t.Fatalf("expected match num=%d, got empty target", tc.wantNum)
				}
				return
			}
			num, _, ok := parseVolumeNumber(target)
			if ok != tc.wantOK || num != tc.wantNum {
				t.Fatalf("parseVolumeNumber(%q) = (num=%d, ok=%v), want (num=%d, ok=%v)", target, num, ok, tc.wantNum, tc.wantOK)
			}
		})
	}
}
