package cli

import (
	"fmt"
	"strings"
)

// parsePath splits a path such as hosts["db1.shop.com"].vars.x into its keys.
func parsePath(p string) ([]string, error) {
	errEmpty := fmt.Errorf("path %s has an empty key", p)
	errBracket := fmt.Errorf(`path %s: a key in brackets must be written as ["<key>"]`, p)
	var keys []string
	s := p
	for {
		var key string
		if strings.HasPrefix(s, "[") {
			end := strings.Index(s, `"]`)
			if !strings.HasPrefix(s, `["`) || end < 0 {
				return nil, errBracket
			}
			key, s = s[2:end], s[end+2:]
		} else {
			end := strings.IndexAny(s, ".[")
			if end < 0 {
				end = len(s)
			}
			key, s = s[:end], s[end:]
			if strings.Contains(key, "]") {
				return nil, errBracket
			}
		}
		if key == "" {
			return nil, errEmpty
		}
		keys = append(keys, key)

		switch {
		case s == "":
			return keys, nil
		case s[0] == '.':
			s = s[1:]
			if s == "" || s[0] == '.' {
				return nil, errEmpty
			}
			if s[0] == '[' {
				return nil, fmt.Errorf("path %s has a dot before [", p)
			}
		case s[0] != '[':
			return nil, errBracket
		}
	}
}
