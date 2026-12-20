package eval

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Secrets in output: the plaintext of a secret and a labeled value print as
// (secret) in every format, and give the real value only through Reveal.
func TestSecretFormat(t *testing.T) {
	s := NewSecret("hunter2")
	v := NewValue(map[string]any{"user": "app", "pass": "hunter2"},
		&Label{Keys: map[string]*Label{"pass": SecretLabel()}})
	for _, got := range []string{
		fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s),
		s.String(), s.GoString(), s.Error(), fmt.Errorf("x: %w", s).Error(),
		fmt.Sprintf("%v %+v %#v %s %q %x", v, v, v, v, v, v), fmt.Sprint([]any{v}), v.GoString(),
		fmt.Sprintf("%v", struct{ S Secret }{s}),
		fmt.Sprintf("%v %+v %#v", &Label{Pieces: []Piece{{Text: "x"}, {Text: "hunter2", Secret: true}}},
			Piece{Text: "hunter2", Secret: true}, Piece{Text: "hunter2", Secret: true}),
	} {
		if strings.Contains(got, "hunter2") || strings.Contains(got, "68756e74657232") {
			t.Errorf("shows the secret: %s", got)
		}
	}
	if s.Reveal() != "hunter2" {
		t.Errorf("reveal %q", s.Reveal())
	}
	if m, ok := v.Reveal().(map[string]any); !ok || m["pass"] != "hunter2" {
		t.Errorf("reveal %v", v.Reveal())
	}
	if !errors.Is(fmt.Errorf("x: %w", s), s) {
		t.Errorf("not an error")
	}
}
