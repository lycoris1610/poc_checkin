package csvout

import "testing"

func TestSafe(t *testing.T) {
	for in, want := range map[string]string{
		"=HYPERLINK(\"x\")": "'=HYPERLINK(\"x\")",
		"+1+cmd":            "'+1+cmd",
		"-1+cmd|' /C calc":  "'-1+cmd|' /C calc",
		"@SUM(A1)":          "'@SUM(A1)",
		"-12.5":             "-12.5",
		"+66812345678":      "+66812345678",
		"ล้อหน้าซ้าย":       "ล้อหน้าซ้าย",
		"":                  "",
		"ok":                "ok",
	} {
		if got := Safe(in); got != want {
			t.Errorf("Safe(%q) = %q, want %q", in, got, want)
		}
	}
}
