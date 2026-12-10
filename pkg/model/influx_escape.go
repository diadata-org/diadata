package models

import (
	"regexp"
	"strings"
)

var (
	influxStringEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	influxRegexEscaper  = strings.NewReplacer(`/`, `\/`)

	// influxDurationRegex matches an InfluxQL duration literal such as 30s, 5m or 1h.
	influxDurationRegex = regexp.MustCompile(`^[0-9]+(ns|u|µ|ms|s|m|h|d|w)$`)
)

// escapeInfluxString escapes a value for use inside a single-quoted InfluxQL string literal.
func escapeInfluxString(s string) string {
	return influxStringEscaper.Replace(s)
}

// escapeInfluxRegex escapes a value for literal use inside an InfluxQL /regex/ literal.
func escapeInfluxRegex(s string) string {
	return influxRegexEscaper.Replace(regexp.QuoteMeta(s))
}
