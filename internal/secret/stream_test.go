package secret

import (
	"bytes"
	"strings"
	"testing"
)

// streamed returns what a stream writes for text in parts of size bytes.
func streamed(t *testing.T, f *Filter, text string, size int, terminal bool) string {
	t.Helper()
	var out bytes.Buffer
	s := f.Stream(&out, terminal)
	for i := 0; i < len(text); i += size {
		if _, err := s.Write([]byte(text[i:min(i+size, len(text))])); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// spec: Variables/Secrets in output (winch exec on one host)
func TestStream(t *testing.T) {
	fake := func(name string) string { return fakeSecret(t, name) }
	tests := []struct {
		name   string
		values []string
		in     string
		want   string
	}{
		{"no secret", nil, "one\ntwo\n", "one\ntwo\n"},
		{"no last newline", nil, "one\ntwo", "one\ntwo"},
		{"not utf-8 and control characters", nil, "a\xff\x00\x1b[31m\r\nb\xc3", "a\xff\x00\x1b[31m\r\nb\xc3"},
		{"a value", []string{"hunter2"}, "pw=hunter2\nhunter2 hunter2", "pw=(secret)\n(secret) (secret)"},
		{"a value at the end", []string{"hunter2"}, "pw=hunter2", "pw=(secret)"},
		{"the start of a value", []string{"hunter2"}, "pw=hunt\ner2\nhunter", "pw=hunt\ner2\nhunter"},
		{"a value of several lines", []string{"line-one\n}\nline-three"}, "a\nline-one\n}\nline-three\nb\n", "a\n(secret)\n(secret)\n(secret)\nb\n"},
		{"the start of a value of several lines", []string{"line-one\n}\nline-three"}, "a\nline-one\n}\nother\n}\n", "a\n(secret)\n}\nother\n}\n"},
		{"a value twice in a row", []string{"ab\nab\nc"}, "ab\nab\nab\nc\n", "ab\n(secret)\n(secret)\n(secret)\n"},
		{"a key", nil, "key:\n" + fake("rsa.txt") + "\nafter\n", "key:\n(secret)\n(secret)\n(secret)\nafter\n"},
		{"a key without its end", nil, "-----BEGIN PRIVATE KEY-----\n" + fake("key_line.txt") + "\n" + fake("key_line.txt"), "(secret)\n(secret)\n(secret)"},
		{"a token", nil, "token " + fake("ghp.txt") + " and " + fake("slack_bot.txt") + "\n", "token (secret) and (secret)\n"},
		{"a value in a line of 200 KiB", []string{"hunter2"}, strings.Repeat("x", 100<<10) + "hunter2" + strings.Repeat("y", 100<<10), strings.Repeat("x", 100<<10) + "(secret)" + strings.Repeat("y", 100<<10)},
		{"a token in a line of 200 KiB", nil, strings.Repeat("x ", 50<<10) + fake("ghp.txt") + strings.Repeat(" y", 50<<10), strings.Repeat("x ", 50<<10) + "(secret)" + strings.Repeat(" y", 50<<10)},
		{"a key header in a line of 200 KiB", nil, strings.Repeat("x ", 50<<10) + "-----BEGIN PRIVATE KEY-----" + strings.Repeat(" y", 50<<10) + "\nbody\n", strings.Repeat("x ", 50<<10) + "(secret)\n(secret)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFilter()
			for _, v := range tt.values {
				f.Add(v)
			}
			if whole := f.Parts([]string{tt.in})[0]; whole != tt.want {
				t.Fatalf("the filter gives %.200q, want %.200q", whole, tt.want)
			}
			sizes := []int{1, 2, 3, 5, 7, 16, 1000}
			if len(tt.in) > 64<<10 {
				sizes = []int{4099, 32 << 10}
			}
			for _, size := range sizes {
				if got := streamed(t, f, tt.in, size, false); got != tt.want {
					t.Errorf("parts of %d bytes: got %.200q (%d bytes), want %.200q (%d bytes)", size, got, len(got), tt.want, len(tt.want))
				}
			}
		})
	}
}

// spec: CLI (winch exec on one host: output passes while the command runs)
func TestStreamPassesLines(t *testing.T) {
	f := NewFilter()
	f.Add("hunter2")
	var out bytes.Buffer
	s := f.Stream(&out, false)
	for _, step := range []struct{ write, want string }{
		{"one\ntw", "one\n"},
		{"o\n", "one\ntwo\n"},
		{"pw=hunt", "one\ntwo\n"},
		{"er2 x\nlast", "one\ntwo\npw=(secret) x\n"},
	} {
		if _, err := s.Write([]byte(step.write)); err != nil {
			t.Fatal(err)
		}
		if out.String() != step.want {
			t.Errorf("after %q: got %q, want %q", step.write, out.String(), step.want)
		}
	}
	if err := s.Close(); err != nil || out.String() != "one\ntwo\npw=(secret) x\nlast" {
		t.Errorf("after the close: got %q, %v", out.String(), err)
	}
}

// spec: CLI (winch exec on one host: no limit of size)
func TestStreamLongLine(t *testing.T) {
	var out bytes.Buffer
	s := NewFilter().Stream(&out, false)
	part := bytes.Repeat([]byte{0}, 32<<10)
	for range 64 {
		if _, err := s.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	if held := 64*len(part) - out.Len(); held > 128<<10 {
		t.Errorf("the stream holds %d bytes of a line of 2 MiB", held)
	}
	if err := s.Close(); err != nil || out.Len() != 64*len(part) {
		t.Errorf("got %d bytes, %v", out.Len(), err)
	}
}

// spec: CLI (winch exec on one host: control characters on a terminal)
func TestStreamTerminal(t *testing.T) {
	f := NewFilter()
	f.Add("hunter2")
	in := "a\x1b[31mb\tc\xff\r\npw=hunter2\x07\u202e\nd\re"
	want := "a?[31mb\tc\xff\npw=(secret)??\nd?e"
	for _, size := range []int{1, 3, 1000} {
		if got := streamed(t, f, in, size, true); got != want {
			t.Errorf("parts of %d bytes: got %q, want %q", size, got, want)
		}
	}
}

// spec: Variables/Secrets in output (winch exec on one host)
func TestStreamCutInLongLine(t *testing.T) {
	ghp := fakeSecret(t, "ghp.txt")
	long := strings.Repeat("x ", 35<<10)
	key := "-----BEGIN PRIVATE KEY----- " + long + "-----END PRIVATE KEY-----"
	tests := []struct {
		name   string
		values []string
		parts  []string
	}{
		{"a token ends in the next part", nil, []string{long + ghp[:20], ghp[20:] + " y\nafter\n"}},
		{"a value ends in the next part", []string{"hunter2"}, []string{long + "hunt", "er2 y\nafter\n"}},
		{"the cut is in a key footer", nil, []string{key + strings.Repeat(" ", streamTail-10), " y\nafter\n"}},
		{"the cut is in a key header", nil, []string{long + "-----BEGIN PRIVATE KEY-----" + strings.Repeat(" ", streamTail-10), " y\nbody\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFilter()
			for _, v := range tt.values {
				f.Add(v)
			}
			var out bytes.Buffer
			s := f.Stream(&out, false)
			for _, p := range tt.parts {
				if _, err := s.Write([]byte(p)); err != nil {
					t.Fatal(err)
				}
			}
			if out.Len() == 0 {
				t.Error("the first part did not pass the limit of a line")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if want := f.Parts([]string{strings.Join(tt.parts, "")})[0]; out.String() != want {
				t.Errorf("got %d bytes that end in %q, want %d bytes that end in %q", out.Len(), out.String()[max(0, out.Len()-40):], len(want), want[max(0, len(want)-40):])
			}
		})
	}
}
