package timeutil

import (
	"testing"
	"time"
)

func TestParseDueText_TableInUserTZ(t *testing.T) {
	ist := ResolveTZ("Asia/Kolkata")
	now := time.Date(2026, 12, 13, 15, 0, 0, 0, ist) // Sun Dec 13, 2026 3:00 PM IST

	cases := []struct {
		input      string
		wantDay    int
		wantHour   int
		wantMinute int
	}{
		{"tomorrow 9:00", 14, 9, 0},
		{"tomorrow morning", 14, 8, 30},
		{"today 5pm", 13, 17, 0},
		{"2026-12-14T09:00:00+05:30", 14, 9, 0},
		{"in 30 mins", 13, 15, 30},
	}

	for _, tc := range cases {
		got, ok := ParseDueText(tc.input, now, "Asia/Kolkata")
		if !ok {
			t.Fatalf("ParseDueText(%q) failed", tc.input)
		}
		localGot := got.In(ist)
		if localGot.Day() != tc.wantDay || localGot.Hour() != tc.wantHour || localGot.Minute() != tc.wantMinute {
			t.Fatalf("ParseDueText(%q) = %s; want day=%d %02d:%02d",
				tc.input, localGot.Format(time.RFC3339), tc.wantDay, tc.wantHour, tc.wantMinute)
		}
	}
}
