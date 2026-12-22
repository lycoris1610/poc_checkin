// Package csvout writes CSV downloads.
package csvout

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// Wanted reports whether the request asked for CSV (format=csv).
func Wanted(c *gin.Context) bool { return strings.EqualFold(c.Query("format"), "csv") }

// Write streams a CSV attachment. It starts with a UTF-8 byte order mark so
// Excel shows Thai and other non-Latin text correctly. rows calls write for
// each row. An error after the first row can't change the status any more:
// it is logged and the download ends early.
func Write(c *gin.Context, filename string, header []string, rows func(write func([]string) error) error) {
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	c.Header("Cache-Control", "no-store")
	c.Status(200)
	_, _ = c.Writer.WriteString("\uFEFF")
	w := csv.NewWriter(c.Writer)
	write := func(r []string) error {
		for i, v := range r {
			r[i] = Safe(v)
		}
		return w.Write(r)
	}
	err := write(header)
	if err == nil {
		err = rows(write)
	}
	w.Flush()
	if err == nil {
		err = w.Error()
	}
	if err != nil {
		slog.ErrorContext(c.Request.Context(), "csv export failed", "err", err, "file", filename)
	}
}

// Safe stops spreadsheet formula injection: a cell a user typed (a note, an
// answer) that starts with = + - @ or a control character would otherwise run
// as a formula when the file is opened in Excel.
func Safe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		// Plain numbers such as -12.5 are left alone.
		if v[0] == '-' || v[0] == '+' {
			if _, err := strconv.ParseFloat(v, 64); err == nil {
				return v
			}
		}
		return "'" + v
	}
	return v
}
