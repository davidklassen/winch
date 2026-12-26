package module_test

import (
	"testing"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/modtest"
)

// A module that reads a field that it did not declare gets an error for
// the step, so a wrong name in a module fails the tests of the module.
func TestUndeclaredField(t *testing.T) {
	var reads func(f module.Fields)
	m := &module.Module{
		Name:   "probe",
		Fields: []module.Field{{Name: "path", Type: module.Path}, {Name: "absent", Type: module.Bool}},
	}
	m.Step = func(f module.Fields) (module.Step, error) {
		reads(f)
		return nil, nil
	}
	values := modtest.Fields(map[string]any{"path": "/a"})
	for name, tt := range map[string]struct {
		reads func(f module.Fields)
		want  string
	}{
		"declared fields": {func(f module.Fields) {
			f.Path("path")
			f.Text("path")
			f.Value("path")
			f.Bool("absent")
			f.Has("absent")
			f.Get("path")
		}, ""},
		"Text":  {func(f module.Fields) { f.Text("pathh") }, "pathh"},
		"Value": {func(f module.Fields) { f.Value("owner") }, "owner"},
		"Path":  {func(f module.Fields) { f.Path("dir") }, "dir"},
		"Bool":  {func(f module.Fields) { f.Bool("abSent") }, "abSent"},
		"Has":   {func(f module.Fields) { f.Has("line") }, "line"},
		"Get":   {func(f module.Fields) { f.Get("content") }, "content"},
	} {
		reads = tt.reads
		_, err := m.NewStep(values, false)
		want := ""
		if tt.want != "" {
			want = "the module probe reads the field " + tt.want + ", which it does not declare"
		}
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
