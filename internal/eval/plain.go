package eval

import (
	"regexp"
	"strings"
)

// typeNames are the words for the types that the expression library
// names in its errors.
var typeNames = map[string]string{
	"int":                     "a number",
	"int64":                   "a number",
	"float64":                 "a number",
	"string":                  "text",
	"bool":                    "true or false",
	"<nil>":                   "a missing value",
	"nil":                     "a missing value",
	"[]interface {}":          "a list",
	"[]any":                   "a list",
	"map[string]interface {}": "a map",
	"map[string]any":          "a map",
}

// typ is the pattern of a type in an error of the library.
const typ = `(<nil>|\[\]interface \{\}|map\[string\]interface \{\}|\[\]any|map\[string\]any|\w+)`

// plains turn the errors of the expression library into plain words. $1
// to $9 are the groups of the pattern. A group that the pattern captures
// with typ shows as the word for the type.
var plains = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`^invalid operation: ` + typ + ` (\S+) ` + typ + `$`), "cannot use $2 on $1 and $3"},
	{regexp.MustCompile(`^invalid operation: (\S+) \(mismatched types ` + typ + ` and ` + typ + `\)$`), "cannot use $1 on $2 and $3"},
	{regexp.MustCompile(`^invalid operation: (\S+) ` + typ + `$`), "cannot use $1 on $2"},
	{regexp.MustCompile(`^invalid operation: int\(string\)$`), "cannot make a number from text"},
	{regexp.MustCompile(`(?s)^invalid operation: int\((.*)\)$`), "cannot make a number from $1"},
	{regexp.MustCompile(`^runtime error: integer divide by zero$`), "division by zero"},
	{regexp.MustCompile(`^index out of range: (-?\d+) \(array length is (\d+)\)$`), "the list has $2 elements, so it has no element $1"},
	{regexp.MustCompile(`(?s)^cannot fetch (.*) from ` + typ + `$`), "cannot read $1 of $2"},
	{regexp.MustCompile(`^interface conversion: interface \{\} is ` + typ + `, not ` + typ + `$`), "needs $2, not $1"},
	{regexp.MustCompile(`^invalid argument for (\w+) \(type ` + typ + `\)$`), "$1 cannot take $2"},
	{regexp.MustCompile(`^cannot use ` + typ + ` as argument \(type ` + typ + `\) to call (\w+) ?$`), "$3 needs $2, not $1"},
	{regexp.MustCompile(`^operator "(\w+)" not defined on ` + typ + `$`), "cannot use $1 on $2"},
	{regexp.MustCompile("(?s)^error parsing regexp: (.*): `(.*)`$"), "$2 is not a regular expression: $1"},
	{regexp.MustCompile(`(?s)^invalid date (.*)$`), "$1 is not a date"},
	{regexp.MustCompile(`(?s)^time: .* duration "(.*)"$`), "$1 is not a duration"},
	{regexp.MustCompile(`JSON|^invalid character`), "the text is not JSON"},
}

// own matches the errors of the functions of winch.
var own = regexp.MustCompile(`(?s)^\w+ needs (text|a map), not `)

func plain(msg string) (string, bool) {
	for _, p := range plains {
		m := p.re.FindStringSubmatch(msg)
		if m == nil {
			continue
		}
		text := p.text
		for i := len(m) - 1; i > 0; i-- {
			word := m[i]
			if name, ok := typeNames[word]; ok && strings.Contains(p.re.String(), typ) {
				word = name
			}
			text = strings.ReplaceAll(text, "$"+string(rune('0'+i)), word)
		}
		return text, true
	}
	return "", false
}

// snippet returns the line of src at the offset off in runes, and a ^
// under that offset. Each line has an indent of two spaces.
func snippet(src string, off int) string {
	line, col := Position(src, off)
	text := strings.ReplaceAll(strings.Split(src, "\n")[line-1], "\t", " ")
	return "\n  " + strings.TrimSuffix(text, "\r") + "\n  " + strings.Repeat(" ", col-1) + "^"
}
