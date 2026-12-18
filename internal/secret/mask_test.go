package secret

import (
	"bytes"
	"encoding/base64"
	"reflect"
	"slices"
	"strings"
	"testing"
	"text/template"
	"unicode/utf8"
)

// spec: Variables/Secrets in output (two evaluations)
func TestPlaceholders(t *testing.T) {
	a, b := Placeholder(1), Placeholder(2)
	if a != "aaaaaaaa" || b != "zzzzzzzzzzzz" {
		t.Errorf("placeholders %q and %q, want aaaaaaaa and zzzzzzzzzzzz", a, b)
	}
	if strings.ContainsAny(a+b, Mark) {
		t.Errorf("placeholders share characters with %q", Mark)
	}
}

// spec: Variables/Secrets in output (three evaluations)
func TestMask(t *testing.T) {
	a, b := Placeholder(1), Placeholder(2)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	tests := []struct {
		real, a, b string
		shown      string
		parts      []string
	}{
		{"allow monit:hunter2\n", "allow monit:" + a + "\n", "allow monit:" + b + "\n", "allow monit:(secret)\n", []string{"hunter2"}},
		{"no secret", "no secret", "no secret", "no secret", nil},
		{"n=8", "n=8", "n=9", "n=(secret)", []string{"8"}},
		{"strong", "weak", "weak", "(secret)", []string{"strong"}},
		{"pre x mid y post", "pre " + a + " mid " + a + " post", "pre " + b + " mid " + b + " post", "pre (secret) mid (secret) post", []string{"x", "y"}},
		{"", a, b, "(secret)", nil},
		{"--user alice --host x --token s3cr3t", "--user " + a + " --host x --token " + a, "--user " + b + " --host x --token " + b, "--user (secret) --host x --token (secret)", []string{"alice", "s3cr3t"}},
		{"k=apple;", "k=" + a + ";", "k=" + b + ";", "k=(secret);", []string{"apple"}},
		{"k=bulb;", "k=" + a + ";", "k=" + b + ";", "k=(secret);", []string{"bulb"}},
		{"k=sofa;", "k=" + a + ";", "k=" + b + ";", "k=(secret);", []string{"sofa"}},
		{"k=club;", "k=" + a + ";", "k=" + b + ";", "k=(secret);", []string{"club"}},
		{"xaapple", "xa" + a, "xa" + b, "xa(secret)", []string{"apple"}},
		{"x1bb;", "x" + a + "b;", "x" + b + "b;", "x(secret)b;", []string{"1b"}},
		{"k=zoo;", "k=" + a + ";", "k=" + b + ";", "k=(secret);", []string{"zoo"}},
		{"x1zz;", "x" + a + "z;", "x" + b + "z;", "x(secret)z;", []string{"1z"}},
		// Plain text that ends in a placeholder letter splits a or b at
		// another place, so the text between two secrets is masked.
		{"1aa2", a + "a" + a, b + "a" + b, "(secret)", []string{"1aa2"}},
		{"1zaz2", a + "za" + a, b + "za" + b, "(secret)", []string{"1zaz2"}},
		{"1xaz2", a + "xaz" + a, b + "xaz" + b, "(secret)", []string{"1xaz2"}},
		{"1azx2", a + "azx" + a, b + "azx" + b, "(secret)azx(secret)", []string{"1", "2"}},
		{":t", a + ":" + a, b + ":" + b, "(secret):(secret)", []string{"t"}},
		{"s-x", "-", "-", "(secret)", []string{"s-x"}},
		{"sweaky", "weak", "weak", "(secret)", []string{"sweaky"}},
		{"ab/cd/ef", a + "/" + a, b + "/" + b, "(secret)/(secret)", []string{"ab", "cd/ef", "ab/cd", "ef"}},
		{"k=" + b64("xabcabcx") + ";", "k=" + b64(a) + ";", "k=" + b64(b) + ";", "k=(secret);", []string{"eGFiY2FiY3g="}},
		// The placeholders differ in the top 6 bits of their first byte,
		// so base64 of a secret that starts with one of ` a b c shares no
		// first character with them.
		{"k=" + b64("cat"), "k=" + b64(a), "k=" + b64(b), "k=(secret)", []string{b64("cat")}},
		{"k=" + b64("`x"), "k=" + b64(a), "k=" + b64(b), "k=(secret)", []string{b64("`x")}},
		{"k=" + b64("bob"), "k=" + b64(a), "k=" + b64(b), "k=(secret)", []string{b64("bob")}},
		{"u " + b64("user:hunter2"), "u " + b64("user:"+a), "u " + b64("user:"+b), "u dXNlcjp(secret)", []string{"odW50ZXIy"}},
	}
	for _, tt := range tests {
		shown, parts := Mask(tt.real, tt.a, tt.b)
		if shown != tt.shown || !slices.Equal(parts, tt.parts) {
			t.Errorf("Mask(%q) = %q, %q; want %q, %q", tt.real, shown, parts, tt.shown, tt.parts)
		}
	}
}

// spec: Variables/Secrets in output (three evaluations)
func TestMaskParts(t *testing.T) {
	line := func(u, t string) string { return "u " + u + " --host x --token " + t + "\n" }
	real, a, b := line("alice", "n3w2"), line(Placeholder(1), Placeholder(1)), line(Placeholder(2), Placeholder(2))
	want := []string{"alice", "n3w2"}
	if _, parts := MaskLines(real+"end", a+"end", b+"end"); !slices.Equal(parts, want) {
		t.Errorf("MaskLines parts = %q, want %q", parts, want)
	}
	lines, ok := Lines([]byte(real), []byte(a), []byte(b))
	if !ok || len(lines) != 1 || !slices.Equal(lines[0].Parts(), want) {
		t.Errorf("Lines = %+v, %v; want one line with parts %q", lines, ok, want)
	}
}

// spec: Variables/Secrets in output (three evaluations)
func TestMaskCoversSecrets(t *testing.T) {
	var texts, secrets []string
	for n := range 3 {
		texts = append(texts, words("az=1", n)...)
		secrets = append(secrets, words("az1", n)...)
	}
	for _, p0 := range texts {
		for _, p1 := range texts {
			for _, two := range []bool{false, true} {
				build := func(s, u string) (string, []bool) {
					parts := []string{p0, s, p1}
					if two {
						parts = append(parts, u, p0)
					}
					var text string
					var secret []bool
					for i, p := range parts {
						text += p
						for range p {
							secret = append(secret, i%2 == 1)
						}
					}
					return text, secret
				}
				a, _ := build(Placeholder(1), Placeholder(1))
				b, _ := build(Placeholder(2), Placeholder(2))
				first := ""
				for _, s := range secrets {
					for _, u := range secrets {
						real, secret := build(s, u)
						shown, _ := Mask(real, a, b)
						if !covers(strings.Split(shown, Mark), real, secret) {
							t.Fatalf("Mask(%q, %q, %q) = %q: shows a part of a secret", real, a, b, shown)
						}
						if first == "" {
							first = shown
						}
						if shown != first {
							t.Fatalf("Mask(%q, %q, %q) = %q, and %q for other secrets", real, a, b, shown, first)
						}
					}
				}
			}
		}
	}
}

// words returns all strings of n characters of the alphabet.
func words(alphabet string, n int) []string {
	if n == 0 {
		return []string{""}
	}
	var out []string
	for _, w := range words(alphabet, n-1) {
		for _, c := range alphabet {
			out = append(out, w+string(c))
		}
	}
	return out
}

// covers reports whether the visible pieces of a masked text, in order, fit
// real at characters that are not secret, with a mask between two pieces.
func covers(pieces []string, real string, secret []bool) bool {
	var fit func(k, at int) bool
	fit = func(k, at int) bool {
		if k == len(pieces) {
			return true
		}
		p := pieces[k]
		for i := at; i+len(p) <= len(real); i++ {
			if k == 0 && i > 0 {
				break
			}
			if k == len(pieces)-1 && i+len(p) != len(real) {
				continue
			}
			if real[i:i+len(p)] != p || slices.Contains(secret[i:i+len(p)], true) {
				continue
			}
			if fit(k+1, i+len(p)) {
				return true
			}
		}
		return false
	}
	return fit(0, 0)
}

// spec: Variables/Secrets in output (secret variables, two evaluations)
func TestMaskValue(t *testing.T) {
	a, b := Placeholder(1), Placeholder(2)
	real := map[string]any{"alice": "$6$aaa$hash", "port": 8080, "on": true, "list": []any{"one-x", "two"}, "text": "a\nkey-line\nb"}
	alt := func(p string) any {
		return map[string]any{"alice": p, "port": p, "on": true, "list": []any{"one-" + p, "two"}, "text": "a\n" + p + "\nb"}
	}
	shown, parts := MaskValue(real, alt(a), alt(b))
	if want := []string{"$6$aaa$hash", "x", "8080", "key-line"}; !reflect.DeepEqual(parts, want) {
		t.Errorf("parts = %q, want %q", parts, want)
	}
	want := map[string]any{"alice": Mark, "port": Mark, "on": true, "list": []any{"one-" + Mark, "two"}, "text": "a\n" + Mark + "\nb"}
	if !reflect.DeepEqual(shown, want) {
		t.Errorf("shown = %#v, want %#v", shown, want)
	}
	if shown, parts := MaskValue(real, real, real); parts != nil || !reflect.DeepEqual(shown, real) {
		t.Errorf("MaskValue of equal values = %#v, %q", shown, parts)
	}
	shown, parts = MaskValue([]any{"secret-1", "secret-2"}, []any{a}, []any{b})
	if !reflect.DeepEqual(parts, []string{"secret-1", "secret-2"}) || !reflect.DeepEqual(shown, []any{Mark, Mark}) {
		t.Errorf("MaskValue of lists of other lengths = %#v, %q", shown, parts)
	}
}

// sec is a secret in the test data.
type sec string

// variant returns data with each secret replaced: 0 keeps the real value.
func variant(data any, n int) any {
	switch d := data.(type) {
	case sec:
		if n == 0 {
			return string(d)
		}
		return Placeholder(n)
	case map[string]any:
		m := map[string]any{}
		for k, v := range d {
			m[k] = variant(v, n)
		}
		return m
	}
	return data
}

func render(t testing.TB, tpl string, data any) []byte {
	t.Helper()
	tmpl, err := template.New("t").Funcs(template.FuncMap{
		"upper": strings.ToUpper,
		"b64":   func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) },
	}).Parse(tpl)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := tmpl.Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	return []byte(out.String())
}

// maskedDiff renders the old content on the host and the new content three
// times, and returns the masked diff, and the diff after the text filter,
// which knows the new secrets.
func maskedDiff(t testing.TB, oldTpl, newTpl string, oldData, newData any) (string, string) {
	t.Helper()
	lines, ok := Lines(render(t, newTpl, variant(newData, 0)), render(t, newTpl, variant(newData, 1)), render(t, newTpl, variant(newData, 2)))
	if !ok {
		return Mark + "\n", Mark + "\n"
	}
	f := NewFilter()
	for _, s := range secrets(newData) {
		f.Add(s)
	}
	d := string(Diff(render(t, oldTpl, variant(oldData, 0)), oldRecord(t, oldTpl, oldData), lines, false))
	return d, f.Parts([]string{d})[0]
}

// oldRecord returns the record that winch kept when it wrote the template
// with data, or nil when no line reads a secret.
func oldRecord(t testing.TB, tpl string, data any) *string {
	t.Helper()
	return recordOf(render(t, tpl, variant(data, 0)), render(t, tpl, variant(data, 1)), render(t, tpl, variant(data, 2)))
}

// recordOf returns the record of a content with its placeholder results, or
// nil when they do not differ.
func recordOf(real, a, b []byte) *string {
	if bytes.Equal(real, a) && bytes.Equal(real, b) {
		return nil
	}
	lines, ok := Lines(real, a, b)
	if !ok {
		return new(Mark + "\n")
	}
	return new(Record(lines))
}

func secrets(data any) []string {
	switch d := data.(type) {
	case sec:
		return []string{string(d)}
	case map[string]any:
		var out []string
		for _, v := range d {
			out = append(out, secrets(v)...)
		}
		return out
	}
	return nil
}

// spec: Variables/Secrets in output (two evaluations, file diffs)
func TestMaskedDiff(t *testing.T) {
	pemOld := fakeSecret(t, "pem_old.txt") + "\n"
	pemNew := fakeSecret(t, "pem_new.txt") + "\n"
	monit := "set httpd unixsocket /run/monit.sock\n  allow monit:{{ .pw }}\nset ssl { verify: enable }\n"
	users := "{{ range $user, $hash := .users }}{{ $user }}@example.com:{{ $hash }}\n{{ end }}"
	keys := "{{ range $k, $v := .m }}{{ $k }}={{ $v }}\n{{ end }}"
	pw := func(s string) any { return map[string]any{"pw": sec(s)} }
	plain := func(s string) any { return map[string]any{"pw": s} }
	tests := []struct {
		name             string
		oldTpl, newTpl   string
		oldData, newData any
		// want is the diff before the text filter.
		want string
	}{
		{name: "rotate a password", oldTpl: monit, newTpl: monit, oldData: pw("oldpass123"), newData: pw("n3wPa55!"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow monit:(secret) (secret value changed)
 set ssl { verify: enable }
`},
		{name: "unrelated change in a file with a secret", oldTpl: monit, newTpl: strings.Replace(monit, "enable", "disable", 1), oldData: pw("same-pass"), newData: pw("same-pass"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
   allow monit:(secret)
-set ssl { verify: enable }
+set ssl { verify: disable }
`},
		{name: "rotate and change the same line", oldTpl: monit, newTpl: strings.Replace(monit, "allow monit:{{ .pw }}", "allow admin:{{ .pw }} read-only", 1), oldData: pw("oldpass123"), newData: pw("n3wPa55!"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow admin:(secret) read-only
 set ssl { verify: enable }
`},
		{name: "delete the secret line, same secret", oldTpl: monit, newTpl: strings.Replace(monit, "  allow monit:{{ .pw }}\n", "", 1), oldData: pw("same-pass"), newData: pw("same-pass"), want: `@@ -1,3 +1,2 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
 set ssl { verify: enable }
`},
		{name: "delete the secret line and rotate", oldTpl: monit, newTpl: strings.Replace(monit, "  allow monit:{{ .pw }}\n", "", 1), oldData: pw("oldpass123"), newData: pw("n3wPa55!"), want: `@@ -1,3 +1,2 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
 set ssl { verify: enable }
`},
		{name: "users: add a user and rotate a hash", oldTpl: users, newTpl: users,
			oldData: map[string]any{"users": map[string]any{"alice": sec("$6$aaa$oldhash"), "bob": sec("$6$bbb$bobhash")}},
			newData: map[string]any{"users": map[string]any{"alice": sec("$6$aaa$newhash"), "bob": sec("$6$bbb$bobhash"), "carol": sec("$6$ccc$carolhash")}},
			want: `@@ -1,2 +1,3 @@
-alice@example.com:(secret)
+alice@example.com:(secret) (secret value changed)
 bob@example.com:(secret)
+carol@example.com:(secret)
`},
		{name: "users: remove a user whose secret stays", oldTpl: users, newTpl: "{{ .keep }}\n" + users,
			oldData: map[string]any{"users": map[string]any{"alice": sec("$6$aaa$alicehash"), "bob": sec("$6$bbb$bobhash")}},
			newData: map[string]any{"users": map[string]any{"alice": sec("$6$aaa$alicehash")}, "keep": sec("$6$bbb$bobhash")},
			want: `@@ -1,2 +1,2 @@
+(secret)
 alice@example.com:(secret)
-bob@example.com:(secret)
`},
		{name: "users: remove a user and the secret", oldTpl: users, newTpl: users,
			oldData: map[string]any{"users": map[string]any{"alice": sec("$6$aaa$alicehash"), "bob": sec("$6$bbb$bobhash")}},
			newData: map[string]any{"users": map[string]any{"alice": sec("$6$aaa$alicehash")}},
			want: `@@ -1,2 +1,1 @@
 alice@example.com:(secret)
-bob@example.com:(secret)
`},
		{name: "upper and base64", oldTpl: "u {{ upper .pw }}\nb {{ b64 .pw }}\n", newTpl: "u {{ upper .pw }}\nb {{ b64 .pw }}\n", oldData: pw("oldpass123"), newData: pw("n3wPa55!"), want: `@@ -1,2 +1,2 @@
-u (secret)
-b (secret)
+u (secret) (secret value changed)
+b (secret) (secret value changed)
`},
		{name: "control flow on a secret", oldTpl: "auth {{ if gt (len .pw) 9 }}strong{{ else }}weak{{ end }} user\n", newTpl: "auth {{ if gt (len .pw) 9 }}strong{{ else }}weak{{ end }} user\n", oldData: pw("short"), newData: pw("a-much-longer-password"), want: `@@ -1,1 +1,1 @@
-auth (secret) user
+auth (secret) user (secret value changed)
`},
		{name: "multi-line key, rotated", oldTpl: "{{ .pw }}", newTpl: "{{ .pw }}", oldData: pw(pemOld), newData: pw(pemNew), want: `@@ -1,4 +1,5 @@
 (secret)
-(secret)
-(secret)
+(secret)
+(secret)
+(secret)
 (secret)
`},
		{name: "secret equals the mark", oldTpl: monit, newTpl: monit, oldData: pw("x"), newData: pw("(secret)"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow monit:(secret) (secret value changed)
 set ssl { verify: enable }
`},
		{name: "secret holds the mark", oldTpl: monit, newTpl: monit, oldData: pw("x"), newData: pw("my(secret)pass"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow monit:(secret) (secret value changed)
 set ssl { verify: enable }
`},
		{name: "secret shares letters with the mark", oldTpl: monit, newTpl: monit, oldData: pw("x"), newData: pw("secbet"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow monit:(secret) (secret value changed)
 set ssl { verify: enable }
`},
		{name: "a plain value becomes secret with a new value", oldTpl: monit, newTpl: monit, oldData: plain("plainpass"), newData: pw("n3wPa55!"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow monit:(secret) (secret value changed)
 set ssl { verify: enable }
`},
		{name: "a plain value becomes secret with the same value", oldTpl: monit, newTpl: monit, oldData: plain("samepass"), newData: pw("samepass"), want: ""},
		{name: "a secret becomes plain with a new value", oldTpl: monit, newTpl: monit, oldData: pw("oldsecret"), newData: plain("newplain"), want: `@@ -1,3 +1,3 @@
 set httpd unixsocket /run/monit.sock
-  allow monit:(secret)
+  allow monit:newplain
 set ssl { verify: enable }
`},
		{name: "add, change, and remove in one hunk", oldTpl: keys, newTpl: keys,
			oldData: map[string]any{"m": map[string]any{"k1": sec("alpha-1"), "k2": sec("bravo-1"), "k3": sec("charlie-1")}},
			newData: map[string]any{"m": map[string]any{"k1": sec("alpha-2"), "k2": sec("bravo-1"), "k4": sec("delta-1")}},
			want: `@@ -1,3 +1,3 @@
-k1=(secret)
+k1=(secret) (secret value changed)
 k2=(secret)
-k3=(secret)
+k4=(secret)
`},
		{name: "a new file", oldTpl: "", newTpl: monit, oldData: nil, newData: pw("n3wPa55!"), want: `@@ -0,0 +1,3 @@
+set httpd unixsocket /run/monit.sock
+  allow monit:(secret)
+set ssl { verify: enable }
`},
		{name: "no secret in the file", oldTpl: "a\nb\n", newTpl: "a\nc\n", oldData: nil, newData: nil, want: "@@ -1,2 +1,2 @@\n a\n-b\n+c\n"},
		{name: "two lines with the same secret, one changes its text", oldTpl: "a {{ .pw }}\nb {{ .pw }}\n", newTpl: "a {{ .pw }}\nc {{ .pw }}\n", oldData: pw("same-pass"), newData: pw("same-pass"), want: `@@ -1,2 +1,2 @@
 a (secret)
-b (secret)
+c (secret)
`},
		{name: "repeated plain lines between secret lines", oldTpl: "PW={{ .pw }}\nc\nc\nPW={{ .pw }}\n", newTpl: "PW={{ .pw }}\nc\nc\nPW={{ .pw }}\n", oldData: pw("oldpass123"), newData: pw("n3wPa55!"), want: `@@ -1,4 +1,4 @@
-PW=(secret)
-c
-c
-PW=(secret)
+PW=(secret) (secret value changed)
+c
+c
+PW=(secret) (secret value changed)
`},
		{name: "a change without a secret line beside a line that is only a secret", oldTpl: "{{ .pw }}\nlisten {{ .port }}\n", newTpl: "{{ .pw }}\nlisten {{ .port }}\n",
			oldData: map[string]any{"pw": sec("hunter2"), "port": 80}, newData: map[string]any{"pw": sec("hunter2"), "port": 8080}, want: `@@ -1,2 +1,2 @@
 (secret)
-listen 80
+listen 8080
`},
		{name: "two secrets on a line, another plain text", oldTpl: "u {{ .u }} --host y --token {{ .t }}\n", newTpl: "u {{ .u }} --host x --token {{ .t }}\n",
			oldData: map[string]any{"u": sec("alice"), "t": sec("old1")}, newData: map[string]any{"u": sec("alice"), "t": sec("old1")}, want: `@@ -1,1 +1,1 @@
-u (secret) --host y --token (secret)
+u (secret) --host x --token (secret)
`},
		{name: "two secrets on a line, both rotated", oldTpl: "u {{ .u }} --host x --token {{ .t }}\n", newTpl: "u {{ .u }} --host x --token {{ .t }}\n",
			oldData: map[string]any{"u": sec("alice"), "t": sec("old1")}, newData: map[string]any{"u": sec("carol"), "t": sec("new2")}, want: `@@ -1,1 +1,1 @@
-u (secret) --host x --token (secret)
+u (secret) --host x --token (secret) (secret value changed)
`},
		{name: "the length of a secret as long as a placeholder", oldTpl: "n={{ len .pw }}\n", newTpl: "n={{ len .pw }}\n", oldData: pw("1234567"), newData: pw("12345678"), want: `@@ -1,1 +1,1 @@
-n=(secret)
+n=(secret) (secret value changed)
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, got := maskedDiff(t, tt.oldTpl, tt.newTpl, tt.oldData, tt.newData)
			if raw != tt.want {
				t.Errorf("diff\n%s\nwant\n%s", raw, tt.want)
			}
			for _, s := range append(secrets(tt.oldData), secrets(tt.newData)...) {
				for _, line := range strings.Split(s, "\n") {
					if utf8.RuneCountInString(line) >= 4 && line != Mark && strings.Contains(got, line) {
						t.Errorf("the diff shows %q", line)
					}
				}
			}
		})
	}
}

// spec: Variables/Secrets in output (file diffs)
func TestMaskedDiffRecord(t *testing.T) {
	const old = "workers = 2\npassword = OLDPASSWORD\nkeep\n"
	const rec = "workers = 2\npassword = (secret)\nkeep\n"
	secretLine := func(text, show string) Line { return Line{Text: text, Show: show, Secret: true} }
	plain := func(text string) Line { return Line{Text: text, Show: text} }
	keep := plain("keep\n")
	const (
		key1         = "-----BEGIN PRIVATE KEY----- AAAA -----END PRIVATE KEY-----"
		key2         = "-----BEGIN PRIVATE KEY----- BBBB -----END PRIVATE KEY-----"
		beginKeyLine = "-----BEGIN PRIVATE KEY-----\n"
		endKeyLine   = "-----END PRIVATE KEY-----\n"
		keyLines3    = beginKeyLine + "AAAA\n" + endKeyLine
	)
	tests := []struct {
		name   string
		old    string
		record *string
		lines  []Line
		// showOther is set for a plain line step.
		showOther bool
		want      string
	}{
		{"a plain line of the record shows", old, new(rec), []Line{plain("workers = 3\n"), secretLine("password = NEWPASSWORD\n", "password = (secret)\n"), keep},
			false, "@@ -1,3 +1,3 @@\n-workers = 2\n-password = (secret)\n+workers = 3\n+password = (secret) (secret value changed)\n keep\n"},
		{"a secret line is dropped and the rest is plain", old, new(rec), []Line{plain("workers = 2\n"), keep},
			false, "@@ -1,3 +1,2 @@\n workers = 2\n-password = (secret)\n keep\n"},
		{"a variable is made plain", old, new(rec), []Line{plain("workers = 2\n"), plain("password = open\n"), keep},
			false, "@@ -1,3 +1,3 @@\n workers = 2\n-password = (secret)\n+password = open\n keep\n"},
		{"a line moves and changes its text", "c OLDPASSWORD\nkeep\n", new("c (secret)\nkeep\n"), []Line{keep, secretLine("d NEWPASSWORD\n", "d (secret)\n")},
			false, "@@ -1,2 +1,2 @@\n-c (secret)\n keep\n+d (secret)\n"},
		{"a line moves past a line in common while its secret changes", "c OLDPASSWORD\nkeep\n", new("c (secret)\nkeep\n"), []Line{keep, secretLine("c NEWPASSWORD\n", "c (secret)\n")},
			false, "@@ -1,2 +1,2 @@\n-c (secret)\n keep\n+c (secret) (secret value changed)\n"},
		{"a line moves with the same secret", "c SAMEPASSWORD\nkeep\n", new("c (secret)\nkeep\n"), []Line{keep, secretLine("c SAMEPASSWORD\n", "c (secret)\n")},
			false, "@@ -1,2 +1,2 @@\n-c (secret)\n keep\n+c (secret)\n"},
		{"a template without a last newline", "c OLDPASSWORD\nkeep\n", new("c (secret)\nkeep\n"), []Line{keep, secretLine("c NEWPASSWORD\n\\ No newline at end of file\n", "c (secret)\n\\ No newline at end of file\n")},
			false, "@@ -1,2 +1,2 @@\n-c (secret)\n keep\n+c (secret) (secret value changed)\n\\ No newline at end of file\n"},
		{"an old line without a last newline", "keep\nc OLDPASSWORD", new("keep\nc (secret)\n"), []Line{keep},
			false, "@@ -1,2 +1,1 @@\n keep\n-c (secret)\n\\ No newline at end of file\n"},
		{"a line that is not in the record is hidden", "workers = 9\nkeep\n", new(rec), []Line{plain("workers = 2\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-(line hidden: may hold a secret)\n+workers = 2\n keep\n"},
		{"the fit with the most plain text wins", "listen 80\nkeep\n", new("(secret)\nlisten (secret)\nlisten 80\nkeep\n"), []Line{plain("listen 81\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-listen 80\n+listen 81\n keep\n"},
		{"a line of a multi-line secret", "[i]\nKEY=OLDKEYVALUE\n[p]\nPSK=OLDPSKVALUE\n", new("(secret)\n(secret)\n(secret)\n(secret)\n"),
			[]Line{{Text: "[i]\n", Show: "(secret)\n", Secret: true, Block: true}, {Text: "KEY=NEW\n", Show: "(secret)\n", Secret: true, Block: true}, {Text: "[p]\n", Show: "(secret)\n", Secret: true, Block: true}},
			false, "@@ -1,4 +1,3 @@\n (secret)\n-(secret)\n+(secret)\n (secret)\n-(secret)\n"},
		{"no record, a new secret", "workers = 2\nkeep\n", nil, []Line{secretLine("password = NEWPASSWORD\n", "password = (secret)\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-(line hidden: may hold a secret)\n+password = (secret)\n keep\n"},
		{"a plain line step shows a line that fits no line of the record", "workers = 2\n", new("pw = (secret)\n"), []Line{plain("workers = 3\n")},
			true, "@@ -1,1 +1,1 @@\n-workers = 2\n+workers = 3\n"},
		{"a plain line step masks a line that fits the record", "pw = OLDPASSWORD\n", new("pw = (secret)\n"), []Line{plain("pw = open\n")},
			true, "@@ -1,1 +1,1 @@\n-pw = (secret)\n+pw = open\n"},
		{"a line step with a secret masks an old line that fits its line", "workers = 2\n", new("pw = (secret)\n"), []Line{secretLine("workers = NEWPASSWORD\n", "workers = (secret)\n")},
			true, "@@ -1,1 +1,1 @@\n-workers = (secret)\n+workers = (secret) (secret value changed)\n"},
		{"a line step with a secret hides a line that fits no line", "threads 2\n", new("pw = (secret)\n"), []Line{secretLine("workers = NEWPASSWORD\n", "workers = (secret)\n")},
			true, "@@ -1,1 +1,1 @@\n-(line hidden: may hold a secret)\n+workers = (secret)\n"},
		{"no record, three secret lines in another order with new values", "A=OLDAAAA\nB=OLDBBBB\nC=OLDCCCC\n", nil,
			[]Line{secretLine("C=NEWCCCC\n", "C=(secret)\n"), secretLine("B=NEWBBBB\n", "B=(secret)\n"), secretLine("A=NEWAAAA\n", "A=(secret)\n")},
			false, "@@ -1,3 +1,3 @@\n-A=(secret)\n-B=(secret)\n-C=(secret)\n+C=(secret) (secret value changed)\n+B=(secret) (secret value changed)\n+A=(secret) (secret value changed)\n"},
		{"no record, a secret line moves with the same secret", "A=SAMEAAAA\nB=SAMEBBBB\n", nil,
			[]Line{secretLine("B=SAMEBBBB\n", "B=(secret)\n"), secretLine("A=SAMEAAAA\n", "A=(secret)\n")},
			false, "@@ -1,2 +1,2 @@\n-A=(secret)\n B=(secret)\n+A=(secret)\n"},
		{"no record, a line with a key that the new content lacks is hidden", "A=OLDAAAA\nD=OLDDDDD\n", nil,
			[]Line{secretLine("A=NEWAAAA\n", "A=(secret)\n")},
			false, "@@ -1,2 +1,1 @@\n-A=(secret)\n-(line hidden: may hold a secret)\n+A=(secret) (secret value changed)\n"},
		{"no record, a plain line moves beside a secret line", "workers = 2\nA=OLDAAAA\n", nil,
			[]Line{secretLine("A=OLDAAAA\n", "A=(secret)\n"), plain("workers = 2\n")},
			false, "@@ -1,2 +1,2 @@\n-workers = 2\n A=(secret)\n+workers = 2\n"},
		{"no record, a new line that is only a secret fits no line", "A=OLDAAAA\nkeep\n", nil,
			[]Line{secretLine("NEWAAAA\n", "(secret)\n"), {Text: "NEWBBBB\n", Show: "(secret)\n", Secret: true, Block: true}, keep},
			false, "@@ -1,2 +1,3 @@\n-(line hidden: may hold a secret)\n+(secret)\n+(secret)\n keep\n"},
		{"no record, an empty line moves beside a secret line", "\nA=OLDAAAA\n", nil,
			[]Line{secretLine("A=OLDAAAA\n", "A=(secret)\n"), plain("\n")},
			false, "@@ -1,2 +1,2 @@\n-\n A=(secret)\n+\n"},
		{"a line that fits no line of the record fits a new line", "A=OLDAAAA\nkeep\n", new("pw = (secret)\nkeep\n"),
			[]Line{secretLine("A=NEWAAAA\n", "A=(secret)\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-A=(secret)\n+A=(secret) (secret value changed)\n keep\n"},
		{"a line of the record wins over a new line", "A=OLDAAAA/v2\nkeep\n", new("A=(secret)\nkeep\n"),
			[]Line{secretLine("A=NEWAAAA/v2\n", "A=(secret)/v2\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-A=(secret)\n+A=(secret)/v2\n keep\n"},
		{"a new line wins over a line of the record that is only a secret", "A=OLDAAAA\nkeep\n", new("(secret)\nkeep\n"),
			[]Line{secretLine("A=NEWAAAA\n", "A=(secret)\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-A=(secret)\n+A=(secret) (secret value changed)\n keep\n"},
		{"no record, a new line with a secret and only white space fits no line", "  name: prod\n  port: 80\n", nil,
			[]Line{secretLine("  NEWAAAA\n", "  (secret)\n")},
			false, "@@ -1,2 +1,1 @@\n-(line hidden: may hold a secret)\n-(line hidden: may hold a secret)\n+  (secret)\n"},
		{"no record, a key line fits a new line", "k=" + key1 + " t=OLDPASSWORD\nkeep\n", nil,
			[]Line{keep, secretLine("k="+key1+" t=NEWPASSWORD\n", "k="+key1+" t=(secret)\n")},
			false, "@@ -1,2 +1,2 @@\n-k=(secret) t=(secret)\n keep\n+k=(secret) t=(secret) (secret value changed)\n"},
		{"no record, no secret, a new line holds the text of the mark", "password=hunter2\nkeep\n", nil, []Line{plain("password=(secret)\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-password=hunter2\n+password=(secret)\n keep\n"},
		{"no record, no secret", "workers = 2\nkeep\n", nil, []Line{plain("workers = 3\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-workers = 2\n+workers = 3\n keep\n"},
		{"a key line fits the record", "k=" + key1 + " t=OLDPASSWORD\nkeep\n", new("k=" + key1 + " t=(secret)\nkeep\n"), []Line{secretLine("k="+key1+" t=NEWPASSWORD\n", "k="+key1+" t=(secret)\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-k=(secret) t=(secret)\n+k=(secret) t=(secret) (secret value changed)\n keep\n"},
		{"a key line that fits no line of the record is hidden", "k=" + key2 + " t=OLDPASSWORD\nkeep\n", new("k=" + key1 + " t=(secret)\nkeep\n"), []Line{secretLine("k="+key1+" t=NEWPASSWORD\n", "k="+key1+" t=(secret)\n"), keep},
			false, "@@ -1,2 +1,2 @@\n-(line hidden: may hold a secret)\n+k=(secret) t=(secret)\n keep\n"},
		{"the key lines of a record", keyLines3 + "t=OLDPASSWORD\n", new(keyLines3 + "t=(secret)\n"), []Line{secretLine("t=NEWPASSWORD\n", "t=(secret)\n")},
			false, "@@ -1,4 +1,1 @@\n-(secret)\n-(secret)\n-(secret)\n-t=(secret)\n+t=(secret) (secret value changed)\n"},
		{"key lines in the context", "a\n" + keyLines3, nil, []Line{plain("A\n"), plain(beginKeyLine), plain("AAAA\n"), plain(endKeyLine)},
			false, "@@ -1,4 +1,4 @@\n-a\n+A\n (secret)\n (secret)\n (secret)\n"},
		{"key lines in the context after the header is gone", keyLines3, nil, []Line{plain("key:\n"), plain("AAAA\n"), plain(endKeyLine)},
			false, "@@ -1,3 +1,3 @@\n-(secret)\n+key:\n (secret)\n (secret)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := string(Diff([]byte(tt.old), tt.record, tt.lines, tt.showOther))
			if got != tt.want {
				t.Errorf("diff\n%s\nwant\n%s", got, tt.want)
			}
			if strings.Contains(got, "OLD") {
				t.Errorf("the diff shows an old value:\n%s", got)
			}
		})
	}
}

// spec: Variables/Secrets in output (file diffs)
func TestRecordAdd(t *testing.T) {
	if got := RecordAdd(nil, "a\n"); got != "a\n" {
		t.Errorf("RecordAdd to no record = %q", got)
	}
	if got := RecordAdd(new("a\nb\n"), "b\n"); got != "a\nb\n" {
		t.Errorf("RecordAdd of a line that the record holds = %q", got)
	}
	if got := RecordAdd(new("a\n"), "b\n"); got != "a\nb\n" {
		t.Errorf("RecordAdd = %q", got)
	}
}

// spec: Variables/Secrets in output (file diffs)
func TestRecord(t *testing.T) {
	const a, b = "aaaaaaaa", "zzzzzzzzzzzz"
	tests := []struct {
		name          string
		real, pa, pb  string
		want, nowhere string
	}{
		{"a secret part", "x\npw=HUNTER\n", "x\npw=" + a + "\n", "x\npw=" + b + "\n", "x\npw=(secret)\n", "HUNTER"},
		{"no last newline", "x\npw=HUNTER", "x\npw=" + a, "x\npw=" + b, "x\npw=(secret)\n", "HUNTER"},
		{"a multi-line secret", "ONE\nTWO\nend\n", a + "\nend\n", b + "\nend\n", "(secret)\n(secret)\nend\n", "ONE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, ok := Lines([]byte(tt.real), []byte(tt.pa), []byte(tt.pb))
			if !ok {
				t.Fatal("Lines: not ok")
			}
			got := Record(lines)
			if got != tt.want || strings.Contains(got, tt.nowhere) {
				t.Errorf("Record = %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets in output (two evaluations)
func TestLinesHidden(t *testing.T) {
	// The placeholder variants have different numbers of lines.
	if _, ok := Lines([]byte("a\nb\n"), []byte("a\n"), []byte("a\nb\nc\n")); ok {
		t.Error("Lines of variants with different line counts: ok")
	}
	lines, ok := Lines([]byte("a\nb\n"), []byte("a\nb\n"), []byte("a\nb\n"))
	if !ok || len(lines) != 2 || lines[0].Secret || lines[1].Show != "b\n" {
		t.Errorf("Lines without a secret = %+v, %v", lines, ok)
	}
	old := []byte("a\nb\nc\n")
	if got, want := string(Diff(old, nil, lines, false)), "@@ -1,3 +1,2 @@\n a\n b\n-c\n"; got != want {
		t.Errorf("Diff without a secret = %q, want the plain diff %q", got, want)
	}
}

// spec: Variables/Secrets in output (two evaluations, file diffs, text
// filter)
func FuzzMaskedDiff(f *testing.F) {
	f.Add("set a\nallow {{.pw}} x\nend\n", "OLD9SECRET", "NEW7SECRET2", "keep\n")
	f.Add("{{.pw}}{{.pw}}\n", "ABCD", "WXYZ", "")
	f.Add("u {{upper .pw}}\nb {{b64 .pw}}\n", "PASS", "PASSWORD", "x\ny\n")
	f.Add("a {{if gt (len .pw) 9}}long{{else}}short{{end}}\nc\nc\n{{.pw}}\n", "ABCDEFGHIJK", "XYZW", "c\n")
	f.Fuzz(func(t *testing.T, tpl, oldPw, newPw, extra string) {
		if !secretChars(oldPw) || !secretChars(newPw) || !templateChars(tpl) || !templateChars(extra) {
			return
		}
		tmpl, err := template.New("t").Funcs(template.FuncMap{
			"upper": strings.ToUpper,
			"b64":   func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) },
		}).Parse(tpl)
		if err != nil {
			return
		}
		run := func(data any) []byte {
			var b strings.Builder
			if tmpl.Execute(&b, data) != nil {
				return nil
			}
			return []byte(b.String())
		}
		newData := map[string]any{"pw": sec(newPw)}
		real := run(variant(newData, 0))
		a, b := run(variant(newData, 1)), run(variant(newData, 2))
		oldData := map[string]any{"pw": sec(oldPw)}
		oldReal, oldA, oldB := run(variant(oldData, 0)), run(variant(oldData, 1)), run(variant(oldData, 2))
		if real == nil || a == nil || b == nil || oldReal == nil || oldA == nil || oldB == nil {
			return
		}
		lines, ok := Lines(real, a, b)
		if !ok {
			return
		}
		record := recordOf(oldReal, oldA, oldB)
		if record != nil && strings.Contains(*record, oldPw) {
			t.Errorf("template %q, old %q: the record shows the secret:\n%s", tpl, oldPw, *record)
		}
		fl := NewFilter()
		fl.Add(newPw)
		old := append(oldReal, extra...)
		raw := string(Diff(old, record, lines, false))
		// The filter knows only the new secret, and it can cut an old secret
		// that holds the new one.
		if strings.Contains(raw, oldPw) {
			t.Errorf("template %q, old %q, new %q: the diff shows the old secret:\n%s", tpl, oldPw, newPw, raw)
		}
		if slices.ContainsFunc(lines, func(l Line) bool { return l.Secret }) {
			if first := string(Diff(old, nil, lines, false)); strings.Contains(first, oldPw) {
				t.Errorf("template %q, old %q, new %q: the diff without a record shows the old secret:\n%s", tpl, oldPw, newPw, first)
			}
		}
		if got := fl.Parts([]string{raw})[0]; strings.Contains(got, newPw) {
			t.Errorf("template %q, old %q, new %q: the diff shows the new secret:\n%s", tpl, oldPw, newPw, got)
		}
	})
}

// secretChars reports whether s is a secret for the fuzz test: 4 to 40
// upper-case letters, which no template text holds.
func secretChars(s string) bool {
	if len(s) < 4 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// templateChars reports whether s has only lower-case text, digits, spaces,
// newlines, and template actions.
func templateChars(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789 \n{}.()$|=-", r) {
			return false
		}
	}
	return true
}
